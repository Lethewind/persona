package main

import (
	"context"
	"fmt"
	"html"
	"log"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type uiState struct {
	Tab    string `json:"tab,omitempty"`
	Q      string `json:"q,omitempty"`
	Open   string `json:"open,omitempty"`
	Notice string `json:"notice,omitempty"`
}

func (s *uiState) normalize() {
	switch s.Tab {
	case "action", "active", "all", "closed", "alerts", "policy":
	default:
		s.Tab = "action"
	}
}

var (
	reMDRefDef     = regexp.MustCompile(`(?m)^(\s{0,3}(?:>\s*)*)\[([^\]\n]+)\]:`)
	reMDLink       = regexp.MustCompile(`\[([^\]]+)\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)`)
	reMDBareLink   = regexp.MustCompile(`\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)`)
	reMDAuto       = regexp.MustCompile(`<([A-Za-z][A-Za-z0-9+.-]*:[^<>\s]*)>`)
	reMDTailLink   = regexp.MustCompile(`\[([^\]]+)\]\(([^)\n]*)$`)
	reMDTailBare   = regexp.MustCompile(`\]\(([^)\n]*)$`)
	reMDTailAuto   = regexp.MustCompile(`<([A-Za-z][A-Za-z0-9+.-]*:[^<>\s]*)$`)
	reBareScheme   = regexp.MustCompile(`(?i)([A-Za-z][A-Za-z0-9+.-]*://[^\s<>|\x60"']*)`)
	reBareWWW      = regexp.MustCompile(`(?i)(^|[\s(*_~|])(www\.[^\s<>|\x60"']+)`)
	reSchemePrefix = regexp.MustCompile(`(?i)^([A-Za-z][A-Za-z0-9+.-]*)://`)
	reFenceOpen    = regexp.MustCompile(`^(?:\s{0,3}>\s*)*\s{0,3}(` + "`" + `{3,}|~{3,})(.*)$`)
	reFenceClose   = regexp.MustCompile(`^(?:\s{0,3}>\s*)*\s{0,3}(` + "`" + `{3,}|~{3,})\s*$`)
)

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func unescapeMDPunct(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			c := s[i+1]
			if (c >= '!' && c <= '/') || (c >= ':' && c <= '@') || (c >= '[' && c <= '`') || (c >= '{' && c <= '~') {
				out.WriteByte(c)
				i++
				continue
			}
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

func isSafeMarkdownHTTPSDest(raw string) bool {
	check := func(s string) bool {
		if s == "" {
			return false
		}
		for i := 0; i < len(s); i++ {
			if s[i] <= 0x20 || s[i] == 0x7f {
				return false
			}
		}
		u, err := url.Parse(s)
		return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
	}
	unesc := unescapeMDPunct(raw)
	return check(raw) && check(unesc) && check(html.UnescapeString(raw)) && check(html.UnescapeString(unesc))
}

func trimBareAutolinkTrail(tok string) string {
	opens := strings.Count(tok, "(")
	closes := strings.Count(tok, ")")
	for len(tok) > 0 {
		last := tok[len(tok)-1]
		if strings.IndexByte("?!.,:*_~'\"", last) >= 0 {
			tok = tok[:len(tok)-1]
			continue
		}
		if last == ')' && closes > opens {
			tok = tok[:len(tok)-1]
			closes--
			continue
		}
		break
	}
	return tok
}

func isNonHTTPSURLScheme(scheme string) bool {
	switch strings.ToLower(scheme) {
	case "http", "file", "ws", "wss", "ftp", "ftps", "ssh", "sftp", "telnet", "gopher":
		return true
	default:
		return false
	}
}

func neutralizeUnsafeURL(raw string) string {
	s := strings.TrimSpace(raw)
	if m := reSchemePrefix.FindStringSubmatch(s); len(m) == 2 {
		s = s[len(m[0]):]
	}
	if len(s) > 4 && strings.EqualFold(s[:4], "www.") {
		s = s[:3] + `\.` + s[4:]
	}
	return s
}

func sanitizeBareUnsafeURLs(seg string) string {
	// First handle explicit scheme:// tokens (http://, file://, ws://, ftp://, and unsafe https://).
	idxs := reBareScheme.FindAllStringSubmatchIndex(seg, -1)
	if len(idxs) > 0 {
		var b strings.Builder
		b.Grow(len(seg))
		prevEnd := 0
		for _, loc := range idxs {
			start, end := loc[2], loc[3]
			b.WriteString(seg[prevEnd:start])
			tok := seg[start:end]
			if start > 0 && isASCIIAlphaNum(seg[start-1]) {
				b.WriteString(tok)
				prevEnd = end
				continue
			}
			m := reSchemePrefix.FindStringSubmatch(tok)
			if len(m) < 2 {
				b.WriteString(tok)
				prevEnd = end
				continue
			}
			scheme := strings.ToLower(m[1])
			trimmed := trimBareAutolinkTrail(tok)
			switch {
			case scheme == "https":
				if isSafeMarkdownHTTPSDest(trimmed) {
					b.WriteString(tok)
				} else {
					b.WriteString(neutralizeUnsafeURL(tok))
				}
			case isNonHTTPSURLScheme(scheme):
				b.WriteString(neutralizeUnsafeURL(tok))
			default:
				b.WriteString(tok)
			}
			prevEnd = end
		}
		b.WriteString(seg[prevEnd:])
		seg = b.String()
	}

	// Neutralize bare GFM www. autolinks (matching wire's checkGFMBareAutolinks).
	seg = reBareWWW.ReplaceAllStringFunc(seg, func(m string) string {
		sub := reBareWWW.FindStringSubmatch(m)
		if len(sub) < 3 {
			return m
		}
		prefix, tok := sub[1], sub[2]
		trimmed := trimBareAutolinkTrail(tok)
		if len(trimmed) > 4 {
			rest := trimmed[4:]
			if strings.ContainsRune(rest, '.') && rest[0] != '.' && rest[len(rest)-1] != '.' {
				return prefix + tok[:3] + `\.` + tok[4:]
			}
		}
		return m
	})
	return seg
}

func sanitizeNonCodeSegment(seg string, cleanupTail bool) string {
	seg = strings.ReplaceAll(seg, `![`, `[`)
	seg = reMDLink.ReplaceAllStringFunc(seg, func(m string) string {
		sub := reMDLink.FindStringSubmatch(m)
		if len(sub) < 3 {
			return m
		}
		if isSafeMarkdownHTTPSDest(sub[2]) {
			return m
		}
		return fmt.Sprintf("%s (%s)", sub[1], neutralizeUnsafeURL(sub[2]))
	})
	// Also handle links whose label contains an inline code span, e.g. [`foo.go`](file:///...).
	seg = reMDBareLink.ReplaceAllStringFunc(seg, func(m string) string {
		sub := reMDBareLink.FindStringSubmatch(m)
		if len(sub) < 2 {
			return m
		}
		if isSafeMarkdownHTTPSDest(sub[1]) {
			return m
		}
		return fmt.Sprintf("] (%s)", neutralizeUnsafeURL(sub[1]))
	})
	seg = reMDAuto.ReplaceAllStringFunc(seg, func(m string) string {
		sub := reMDAuto.FindStringSubmatch(m)
		if len(sub) < 2 {
			return m
		}
		if isSafeMarkdownHTTPSDest(sub[1]) {
			return m
		}
		return neutralizeUnsafeURL(sub[1])
	})
	if cleanupTail {
		seg = reMDTailLink.ReplaceAllStringFunc(seg, func(m string) string {
			sub := reMDTailLink.FindStringSubmatch(m)
			if len(sub) < 3 {
				return m
			}
			return fmt.Sprintf("%s (%s)", sub[1], neutralizeUnsafeURL(sub[2]))
		})
		seg = reMDTailBare.ReplaceAllStringFunc(seg, func(m string) string {
			sub := reMDTailBare.FindStringSubmatch(m)
			if len(sub) < 2 {
				return m
			}
			return fmt.Sprintf("] (%s)", neutralizeUnsafeURL(sub[1]))
		})
		seg = reMDTailAuto.ReplaceAllStringFunc(seg, func(m string) string {
			sub := reMDTailAuto.FindStringSubmatch(m)
			if len(sub) < 2 {
				return m
			}
			return neutralizeUnsafeURL(sub[1])
		})
	}
	return sanitizeBareUnsafeURLs(seg)
}

func sanitizeNonFencedChunk(chunk string, cleanupTail bool) string {
	chunk = reMDRefDef.ReplaceAllString(chunk, `$1($2):`)
	n := len(chunk)
	if n == 0 {
		return chunk
	}
	// Pre-index maximal backtick runs so unmatched opening backticks stay plain text (matching wire.CheckView).
	runsByLen := make(map[int][]int)
	runCursor := make(map[int]int)
	for i := 0; i < n; {
		if chunk[i] != '`' {
			i++
			continue
		}
		run := 0
		for i+run < n && chunk[i+run] == '`' {
			run++
		}
		runsByLen[run] = append(runsByLen[run], i)
		i += run
	}

	var out strings.Builder
	out.Grow(n)
	segStart := 0
	for i := 0; i < n; {
		if chunk[i] == '\\' && i+1 < n {
			i += 2
			continue
		}
		if chunk[i] != '`' {
			i++
			continue
		}
		run := 0
		for i+run < n && chunk[i+run] == '`' {
			run++
		}
		positions := runsByLen[run]
		cur := runCursor[run]
		for cur < len(positions) && positions[cur] <= i {
			cur++
		}
		runCursor[run] = cur
		if cur < len(positions) {
			out.WriteString(sanitizeNonCodeSegment(chunk[segStart:i], false))
			end := positions[cur] + run
			out.WriteString(chunk[i:end])
			i = end
			segStart = end
			continue
		}
		i += run
	}
	out.WriteString(sanitizeNonCodeSegment(chunk[segStart:], cleanupTail))
	return out.String()
}

func sanitizeMarkdownWithMode(text string, cleanupTail bool) string {
	lines := strings.Split(text, "\n")
	var out strings.Builder
	out.Grow(len(text))

	var plainBuf []string
	hasWritten := false
	writeLineBreak := func() {
		if hasWritten {
			out.WriteByte('\n')
		}
		hasWritten = true
	}
	flushPlain := func(isLast bool) {
		if len(plainBuf) == 0 {
			return
		}
		writeLineBreak()
		chunk := strings.Join(plainBuf, "\n")
		out.WriteString(sanitizeNonFencedChunk(chunk, cleanupTail && isLast))
		plainBuf = plainBuf[:0]
	}

	inFence := false
	var fenceChar byte
	fenceWidth := 0

	for idx, line := range lines {
		isLast := idx == len(lines)-1
		if !inFence {
			if m := reFenceOpen.FindStringSubmatch(line); len(m) == 3 {
				// CommonMark §4.5: backtick fence info strings cannot contain backticks.
				if m[1][0] != '`' || !strings.ContainsRune(m[2], '`') {
					flushPlain(false)
					writeLineBreak()
					inFence = true
					fenceChar = m[1][0]
					fenceWidth = len(m[1])
					out.WriteString(line)
					continue
				}
			}
			plainBuf = append(plainBuf, line)
		} else {
			writeLineBreak()
			out.WriteString(line)
			if m := reFenceClose.FindStringSubmatch(line); len(m) == 2 && m[1][0] == fenceChar && len(m[1]) >= fenceWidth {
				inFence = false
				fenceChar = 0
				fenceWidth = 0
			}
		}
		if isLast && !inFence {
			flushPlain(true)
		}
	}
	return strings.TrimSpace(out.String())
}

func sanitizeMarkdown(text string) string {
	return sanitizeMarkdownWithMode(text, false)
}

func prepareReportMarkdown(raw string, maxRunes int) string {
	clean := sanitizeMarkdown(raw)
	if clean == "" {
		return ""
	}
	truncated := truncRunes(clean, maxRunes)
	if truncated == clean {
		return clean
	}
	return sanitizeMarkdownWithMode(truncated, true)
}

// classifyCheckViewError returns a fixed, URL-free error category for wire.CheckView failures
// so raw URLs, query tokens, or report fragments never leak into logs.
func classifyCheckViewError(err error) string {
	if err == nil {
		return "none"
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "markdown links are https"):
		return "markdown_invalid_link"
	case strings.Contains(msg, "markdown reference links"):
		return "markdown_reference_link"
	case strings.Contains(msg, "markdown has no images"):
		return "markdown_image_disallowed"
	case strings.Contains(msg, "markdown"):
		return "markdown_validation_error"
	default:
		return "view_validation_error"
	}
}

func degradeCaseReportIfNeeded(v *wire.View, reportSectionIdx int, fallbackText string, seq int, id string) {
	if v == nil {
		return
	}
	err := wire.CheckView(v)
	if err == nil || reportSectionIdx < 0 || reportSectionIdx >= len(v.Sections) {
		return
	}
	log.Printf("[feishu-oncall] case #%d (%s) stage=render_report_check_view reason=%s; degrading report block to ComponentText", seq, id, classifyCheckViewError(err))
	v.Sections[reportSectionIdx].Items = []wire.Component{{
		Type: wire.ComponentText,
		Text: fallbackText,
	}}
}

func fmtTs(ms int64) string {
	if ms <= 0 {
		return "-"
	}
	return time.UnixMilli(ms).In(time.Local).Format("01-02 15:04")
}

func rowIcon(r *ext.UIRequest, icon string) string {
	if r != nil && r.UIVersion >= 3 {
		return icon
	}
	return ""
}

func actionID(prefix, id string) string {
	full := prefix + id
	if len(full) <= 128 {
		return full
	}
	return full[:128]
}

func (a *extensionApp) renderHome(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	var s uiState
	_ = r.DecodeState(&s)
	s.normalize()

	bot := a.currentBot()
	store := a.currentStore()

	var health *oncallHealth
	var healthErr error
	if bot != nil {
		health = bot.Health()
	} else {
		healthErr = fmt.Errorf("%s", uiText(r, "诊断助手尚未初始化"))
	}

	if s.Open != "" && bot != nil {
		detail, err := bot.GetCaseDetail(s.Open)
		if err == nil && detail != nil {
			return a.renderCaseDetail(r, s, detail), nil
		}
		s.Open = ""
		if err != nil {
			s.Notice = uiText(r, "读取 Case 详情失败：") + truncRunes(err.Error(), 120)
		}
	}

	var activeCount, codeChangeCount int
	var casesErr error
	if store != nil {
		_, activeCount, codeChangeCount, casesErr = store.caseCounts()
	} else {
		casesErr = fmt.Errorf("%s", uiText(r, "oncall.db 尚未打开"))
	}

	botState := uiText(r, "离线")
	if healthErr == nil && health != nil {
		if health.Bot.Connected {
			botState = uiText(r, "在线")
		} else {
			botState = uiText(r, "连接中")
		}
	}
	runtimeMode := uiText(r, "纯 Go 内置")

	topItems := []wire.Component{}
	if s.Notice != "" {
		topItems = append(topItems, wire.Component{Type: wire.ComponentText, Text: truncRunes(s.Notice, 600)})
	}
	if healthErr != nil {
		topItems = append(topItems, wire.Component{
			Type: wire.ComponentText,
			Text: truncRunes(uiText(r, "诊断助手插件尚未就绪：")+healthErr.Error(), 600),
		})
	} else if r.UIVersion >= 2 {
		topItems = append(topItems, wire.Component{
			Type: wire.ComponentStatGrid,
			Stats: []wire.Stat{
				{Label: uiText(r, "飞书值班"), Value: botState},
				{Label: uiText(r, "需改码/高优"), Value: fmt.Sprint(codeChangeCount)},
				{Label: uiText(r, "活跃 Case"), Value: fmt.Sprint(activeCount)},
				{Label: uiText(r, "运行形态"), Value: runtimeMode},
			},
		})
	}

	if s.Tab == "alerts" {
		topItems = append(topItems, wire.Component{Type: wire.ComponentButton, Title: uiText(r, "返回值班列表"), Action: &wire.Action{ID: "home"}})
	} else if r.UIVersion >= 2 {
		topItems = append(topItems, wire.Component{Type: wire.ComponentButton, Title: uiText(r, "告警"), Action: &wire.Action{ID: "alerts"}})
		topItems = append(topItems, wire.Component{
			Type:  wire.ComponentSegmented,
			Name:  "tab",
			Value: s.Tab,
			Choices: []wire.Choice{
				{Value: "action", Title: uiText(r, "需改码/高优")},
				{Value: "active", Title: uiText(r, "活跃排查")},
				{Value: "all", Title: uiText(r, "全部 Case")},
				{Value: "closed", Title: uiText(r, "已闭环")},
				{Value: "policy", Title: uiText(r, "策略与倾向")},
			},
			Action: &wire.Action{ID: "switch_tab", Submit: true},
		})
	}

	sections := []wire.Section{}
	if len(topItems) > 0 {
		sections = append(sections, wire.Section{Items: topItems})
	}
	if s.Tab == "alerts" {
		sections = append(sections, renderAlertList(r, bot))
		return &wire.View{Title: uiText(r, "诊断助手 · 告警"), State: ext.EncodeState(s), Sections: sections}, nil
	}
	if s.Tab == "policy" {
		if bot != nil && bot.cfg.watchJoins() {
			sections = append(sections, bot.joinSection(r))
		}
		sections = append(sections, a.renderPolicySections(r)...)
		return &wire.View{
			Title:    fmt.Sprintf(uiText(r, "%s · 策略与倾向"), nonEmpty(a.name, uiText(r, "诊断助手"))),
			State:    ext.EncodeState(s),
			Sections: sections,
		}, nil
	}

	var cases []oncallCase
	if casesErr == nil {
		filter := caseFilter{Query: s.Q, Status: s.Tab}
		if s.Tab == "action" {
			filter.Status, filter.Actionable = "", true
		}
		cases, casesErr = store.searchCases(filter, 40, nil)
	}
	sections = append(sections, a.renderCasesSection(r, cases, casesErr))
	sections = append(sections, a.renderOpsSection(r, health))
	if bot != nil {
		if checks := bot.checks.section(r); len(checks.Items) > 0 {
			sections = append(sections, checks)
		}
	}

	v := &wire.View{
		Title:    fmt.Sprintf(uiText(r, "%s · 活跃 %d / 需改码 %d"), nonEmpty(a.name, uiText(r, "诊断助手")), activeCount, codeChangeCount),
		State:    ext.EncodeState(s),
		Sections: sections,
	}
	if r.UIVersion >= 3 {
		v.Search = &wire.Search{
			Placeholder: uiText(r, "搜索 Case 编号、标题、根因、Service、业务标识、LogID"),
			Value:       s.Q,
			Action:      wire.Action{ID: "search"},
		}
	}
	return v, nil
}

const maxPolicyRowsPerSection = 60

func (a *extensionApp) renderPolicySections(r *ext.UIRequest) []wire.Section {
	cfg := a.currentConfig()
	cfg.normalize()
	loader := a.currentPolicyLoader()
	snap := buildPolicySnapshot(cfg, loader)

	filterCount := len(snap.BlockedChatKeywords) + len(snap.IgnoreSenderIDs) + len(snap.IgnoreSenderNames) + len(snap.IgnoreTextMarkers)
	allowedStat := uiText(r, "不限")
	if snap.EffectiveAllowedCount > 0 {
		allowedStat = fmt.Sprint(snap.EffectiveAllowedCount)
	}
	prefsStat := uiText(r, "未配置")
	if strings.TrimSpace(snap.RoutingPreferences) != "" {
		prefsStat = uiText(r, "已配置")
	}

	overviewItems := []wire.Component{}
	if r.UIVersion >= 2 {
		overviewItems = append(overviewItems, wire.Component{
			Type: wire.ComponentStatGrid,
			Stats: []wire.Stat{
				{Label: uiText(r, "黑名单群"), Value: fmt.Sprint(snap.EffectiveBlockedCount)},
				{Label: uiText(r, "白名单群"), Value: allowedStat},
				{Label: uiText(r, "过滤词条"), Value: fmt.Sprint(filterCount)},
				{Label: uiText(r, "Agent 倾向"), Value: prefsStat},
			},
		})
	} else {
		overviewItems = append(overviewItems, wire.Component{
			Type: wire.ComponentText,
			Text: fmt.Sprintf(uiText(r, "生效统计：黑名单群 %d ｜ 白名单群 %s ｜ 过滤词条 %d ｜ Agent 倾向：%s"),
				snap.EffectiveBlockedCount, allowedStat, filterCount, prefsStat),
		})
	}
	overviewItems = append(overviewItems, wire.Component{
		Type: wire.ComponentText,
		Text: uiText(r, "黑名单始终优先于白名单；白名单留空表示不限制，且仅作用于诊断助手（与 Persona 内置机器人群白名单相互独立）。修改保存后立即热生效，无需重启。"),
	})

	// 1. Blocked chats section
	blockedItems := []wire.Component{}
	fileBlockedSet := map[string]bool{}
	for i, id := range snap.BlockedChatIDs {
		fileBlockedSet[id] = true
		if i >= maxPolicyRowsPerSection {
			blockedItems = append(blockedItems, wire.Component{
				Type: wire.ComponentText,
				Text: fmt.Sprintf(uiText(r, "另有 %d 条黑名单群未展开，可通过 MCP 工具 feishuoncall_policy_get 查看完整列表。"), len(snap.BlockedChatIDs)-maxPolicyRowsPerSection),
			})
			break
		}
		note := strings.TrimSpace(snap.BlockedChatNotes[id])
		sub := uiText(r, "未填写备注 · 点此移除")
		if note != "" {
			sub = note + uiText(r, " · 点此移除")
		}
		blockedItems = append(blockedItems, wire.Component{
			Type:     wire.ComponentRow,
			Icon:     rowIcon(r, "warning"),
			Title:    truncRunes(id, 120),
			Subtitle: truncRunes(sub, 180),
			Badge:    &wire.Badge{Text: uiText(r, "移除"), Tone: wire.ToneDanger},
			Action: &wire.Action{
				ID:      actionID("policy_rm_blocked:", id),
				Confirm: fmt.Sprintf(uiText(r, "确认将群 %s 移出黑名单？"), truncRunes(id, 64)),
			},
		})
	}
	staticBlocked := sortedExtraChatIDs(cfg.ParsedBlockedChatIDs(), fileBlockedSet)
	for i, id := range staticBlocked {
		if i >= 20 {
			break
		}
		blockedItems = append(blockedItems, wire.Component{
			Type:     wire.ComponentRow,
			Icon:     rowIcon(r, "warning"),
			Title:    truncRunes(id, 120),
			Subtitle: uiText(r, "来自扩展静态配置 blocked_chat_ids（请在扩展配置中修改）"),
			Badge:    &wire.Badge{Text: uiText(r, "静态配置"), Tone: wire.ToneNeutral},
		})
	}
	if len(blockedItems) == 0 {
		blockedItems = append(blockedItems, wire.Component{
			Type: wire.ComponentText,
			Text: uiText(r, "当前未配置黑名单群 ID。"),
		})
	}
	blockedItems = append(blockedItems,
		wire.Component{Type: wire.ComponentDivider},
		wire.Component{
			Type:        wire.ComponentField,
			Name:        "add_blocked_id",
			Label:       uiText(r, "添加黑名单群 ID"),
			Kind:        wire.FieldKindText,
			Placeholder: uiText(r, "输入 oc_example_group 或数字群 ID"),
		},
		wire.Component{
			Type:        wire.ComponentField,
			Name:        "add_blocked_note",
			Label:       uiText(r, "黑名单备注（可选）"),
			Kind:        wire.FieldKindText,
			Placeholder: uiText(r, "例如：周会群 / 保密群 / 非排障群"),
		},
		wire.Component{
			Type:   wire.ComponentButton,
			Title:  uiText(r, "添加到黑名单"),
			Action: &wire.Action{ID: "policy_add_blocked", Submit: true},
		},
	)

	// 2. Allowed chats section
	allowedItems := []wire.Component{
		{
			Type: wire.ComponentText,
			Text: uiText(r, "留空表示不限制（响应所有未被屏蔽的群）；填写后仅响应白名单内群，且黑名单始终优先。与 Persona 内置机器人群白名单相互独立。"),
		},
	}
	fileAllowedSet := map[string]bool{}
	for i, id := range snap.AllowedChatIDs {
		fileAllowedSet[id] = true
		if i >= maxPolicyRowsPerSection {
			allowedItems = append(allowedItems, wire.Component{
				Type: wire.ComponentText,
				Text: fmt.Sprintf(uiText(r, "另有 %d 条白名单群未展开，可通过 MCP 工具 feishuoncall_policy_get 查看完整列表。"), len(snap.AllowedChatIDs)-maxPolicyRowsPerSection),
			})
			break
		}
		note := strings.TrimSpace(snap.AllowedChatNotes[id])
		sub := uiText(r, "未填写备注 · 点此移除")
		if note != "" {
			sub = note + uiText(r, " · 点此移除")
		}
		allowedItems = append(allowedItems, wire.Component{
			Type:     wire.ComponentRow,
			Icon:     rowIcon(r, "check"),
			Title:    truncRunes(id, 120),
			Subtitle: truncRunes(sub, 180),
			Badge:    &wire.Badge{Text: uiText(r, "移除"), Tone: wire.ToneCaution},
			Action: &wire.Action{
				ID:      actionID("policy_rm_allowed:", id),
				Confirm: fmt.Sprintf(uiText(r, "确认将群 %s 移出白名单？"), truncRunes(id, 64)),
			},
		})
	}
	staticAllowed := sortedExtraChatIDs(cfg.ParsedAllowedChatIDs(), fileAllowedSet)
	for i, id := range staticAllowed {
		if i >= 20 {
			break
		}
		allowedItems = append(allowedItems, wire.Component{
			Type:     wire.ComponentRow,
			Icon:     rowIcon(r, "check"),
			Title:    truncRunes(id, 120),
			Subtitle: uiText(r, "来自扩展静态配置 allowed_chat_ids（请在扩展配置中修改）"),
			Badge:    &wire.Badge{Text: uiText(r, "静态配置"), Tone: wire.ToneNeutral},
		})
	}
	if len(snap.AllowedChatIDs) == 0 && len(staticAllowed) == 0 {
		allowedItems = append(allowedItems, wire.Component{
			Type: wire.ComponentText,
			Text: uiText(r, "当前白名单为空（不限制响应群）。"),
		})
	}
	allowedItems = append(allowedItems,
		wire.Component{Type: wire.ComponentDivider},
		wire.Component{
			Type:        wire.ComponentField,
			Name:        "add_allowed_id",
			Label:       uiText(r, "添加白名单群 ID"),
			Kind:        wire.FieldKindText,
			Placeholder: uiText(r, "输入 oc_example_group 或数字群 ID"),
		},
		wire.Component{
			Type:        wire.ComponentField,
			Name:        "add_allowed_note",
			Label:       uiText(r, "白名单备注（可选）"),
			Kind:        wire.FieldKindText,
			Placeholder: uiText(r, "例如：核心排障值班群"),
		},
		wire.Component{
			Type:   wire.ComponentButton,
			Title:  uiText(r, "添加到白名单"),
			Action: &wire.Action{ID: "policy_add_allowed", Submit: true},
		},
	)

	// 3. Filter lists & Agent routing preferences
	multiKind := wire.FieldKindText
	if r.UIVersion >= 6 {
		multiKind = wire.FieldKindMultiline
	}
	filterItems := []wire.Component{
		{
			Type:        wire.ComponentField,
			Name:        "blocked_chat_keywords",
			Label:       uiText(r, "群名屏蔽关键词（逗号或换行分隔）"),
			Kind:        multiKind,
			Value:       truncRunes(strings.Join(snap.BlockedChatKeywords, ", "), 1900),
			Placeholder: uiText(r, "周会, 例会, 保密, 闲聊"),
		},
		{
			Type:        wire.ComponentField,
			Name:        "ignore_sender_names",
			Label:       uiText(r, "忽略发送人名称（逗号或换行分隔）"),
			Kind:        multiKind,
			Value:       truncRunes(strings.Join(snap.IgnoreSenderNames, ", "), 1900),
			Placeholder: uiText(r, "系统消息, 小助手, 诊断助手"),
		},
		{
			Type:        wire.ComponentField,
			Name:        "ignore_sender_ids",
			Label:       uiText(r, "忽略发送人 ID（逗号或换行分隔）"),
			Kind:        wire.FieldKindText,
			Value:       truncRunes(strings.Join(snap.IgnoreSenderIDs, ", "), 1900),
			Placeholder: "1",
		},
		{
			Type:        wire.ComponentField,
			Name:        "ignore_text_markers",
			Label:       uiText(r, "忽略消息文本标记（逗号或换行分隔）"),
			Kind:        multiKind,
			Value:       truncRunes(strings.Join(snap.IgnoreTextMarkers, ", "), 1900),
			Placeholder: uiText(r, "不用查, 已解决, 搞定了"),
		},
		{
			Type:        wire.ComponentField,
			Name:        "routing_preferences",
			Label:       uiText(r, "主 Agent 路由与排障倾向（≤1000 字，仅供参考不越权）"),
			Kind:        multiKind,
			Value:       truncRunes(snap.RoutingPreferences, maxRoutingPreferencesRunes),
			Placeholder: uiText(r, "例如：涉及线上报错/日志追查优先排障；纯排期/同步类询问静默忽略；群内结论偏简洁直观"),
		},
		{
			Type:   wire.ComponentButton,
			Title:  uiText(r, "保存过滤词表与倾向"),
			Action: &wire.Action{ID: "policy_save_filters", Submit: true},
		},
	}

	// 4. Static extension config summary (read-only)
	inboxMode := uiText(r, "仅需改码 / P0 / 待纠偏同步进 Inbox（inbox_all_open=false）")
	if snap.InboxAllOpen {
		inboxMode = uiText(r, "全部未闭环 Case 同步进 Inbox（inbox_all_open=true）")
	}
	groupOnlyText := uiText(r, "关闭（允许群聊与私聊）")
	if snap.GroupMessagesOnly {
		groupOnlyText = uiText(r, "开启（仅响应群消息）")
	}
	staticSummary := strings.Join([]string{
		uiText(r, "Inbox 同步口径：") + inboxMode,
		uiText(r, "Inbox 分拣规则（triage_rules）：") + truncRunes(nonEmpty(snap.TriageRules, uiText(r, "默认规则")), 600),
		fmt.Sprintf(uiText(r, "自动拉群人数上限（max_group_members）：%d 人"), snap.MaxGroupMembers),
		uiText(r, "仅响应群消息（group_messages_only）：") + groupOnlyText,
	}, "\n")

	return []wire.Section{
		{Title: uiText(r, "生效策略概览"), Items: overviewItems},
		{Title: fmt.Sprintf(uiText(r, "群黑名单（%d）"), snap.EffectiveBlockedCount), Items: blockedItems},
		{Title: fmt.Sprintf(uiText(r, "群白名单（%s）"), allowedStat), Items: allowedItems},
		{Title: uiText(r, "过滤词表与 Agent 倾向"), Items: filterItems},
		{Title: uiText(r, "扩展静态配置摘要（只读）"), Items: []wire.Component{{Type: wire.ComponentText, Text: staticSummary}}},
	}
}

func sortedExtraChatIDs(staticSet, fileSet map[string]bool) []string {
	out := make([]string, 0)
	for id := range staticSet {
		if !fileSet[id] {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func (a *extensionApp) renderCasesSection(r *ext.UIRequest, cases []oncallCase, casesErr error) wire.Section {
	if casesErr != nil {
		return wire.Section{
			Title: uiText(r, "值班 Case 列表"),
			Items: []wire.Component{{Type: wire.ComponentText, Text: uiText(r, "加载 Case 列表失败：") + truncRunes(casesErr.Error(), 300)}},
		}
	}
	rows := []wire.Component{}
	for _, c := range cases {
		badgeText := c.Severity + " · " + c.Status
		badgeTone := wire.ToneNeutral
		if c.NeedsCodeChange && c.Status != "closed" {
			badgeText = c.Severity + uiText(r, " · 需改码")
			badgeTone = wire.ToneCaution
		} else if c.Severity == "P0" && c.Status != "closed" {
			badgeTone = wire.ToneDanger
		} else if c.Status == "verified" || c.Status == "closed" {
			badgeTone = wire.TonePositive
		}

		subParts := []string{
			nonEmpty(c.ChatName, c.ChatID),
			nonEmpty(c.Service, uiText(r, "待定")),
			fmtTs(c.UpdatedAt),
		}
		if rc := strings.TrimSpace(nonEmpty(c.RootCause, c.Summary)); rc != "" {
			subParts = append(subParts, truncRunes(rc, 90))
		}
		rows = append(rows, wire.Component{
			Type:     wire.ComponentRow,
			Icon:     rowIcon(r, "shield"),
			Title:    truncRunes(fmt.Sprintf("#%d %s", c.Seq, nonEmpty(c.Title, c.ID)), 120),
			Subtitle: truncRunes(strings.Join(subParts, " ｜ "), 180),
			Badge:    &wire.Badge{Text: badgeText, Tone: badgeTone},
			Action:   &wire.Action{ID: actionID("open:", c.ID)},
		})
		if chatURL := feishuChatApplink(c.ChatID); chatURL != "" {
			rows = append(rows, wire.Component{
				Type:  wire.ComponentLink,
				Title: truncRunes(fmt.Sprintf(uiText(r, "打开飞书群聊 · #%d %s"), c.Seq, nonEmpty(c.ChatName, c.ChatID)), 80),
				URL:   chatURL,
			})
		}
	}
	if len(cases) == 0 {
		rows = append(rows, wire.Component{
			Type: wire.ComponentText,
			Text: uiText(r, "当前筛选条件下没有诊断助手 Case。"),
		})
	}
	return wire.Section{
		Title: fmt.Sprintf(uiText(r, "值班 Case 列表（%d）"), len(cases)),
		Items: rows,
	}
}

func (a *extensionApp) renderOpsSection(r *ext.UIRequest, health *oncallHealth) wire.Section {
	items := []wire.Component{}
	cfg := a.currentConfig()
	lines := []string{
		uiText(r, "纯 Go 插件内置 SQLite 与三路长连接，所有事件统一直投主 Agent 按目标机可用能力调度排障。"),
	}
	if health != nil {
		lines = append(lines, fmt.Sprintf(uiText(r, "飞书连接：app=%s profile=%s msg=%t added=%t card=%t active_runs=%d"),
			nonEmpty(health.Bot.AppID, cfg.AppID), nonEmpty(health.Bot.Profile, cfg.LarkProfile),
			health.Bot.Channels.MessageReceive, health.Bot.Channels.BotAdded, health.Bot.Channels.CardCallback,
			health.Bot.ActiveRuns))
		if health.Bot.LastError != "" {
			lines = append(lines, uiText(r, "连接备注：")+truncRunes(health.Bot.LastError, 180))
		}
	}
	items = append(items, wire.Component{Type: wire.ComponentText, Text: strings.Join(lines, "\n")})
	items = append(items, wire.Component{
		Type:   wire.ComponentButton,
		Title:  uiText(r, "刷新状态"),
		Action: &wire.Action{ID: "refresh"},
	})
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: uiText(r, "一键诊断"), Action: &wire.Action{ID: "setup_check"}})
	return wire.Section{Title: uiText(r, "运行与隔离边界"), Items: items}
}

func (a *extensionApp) renderCaseDetail(r *ext.UIRequest, s uiState, detail *oncallCaseDetail) *wire.View {
	c := detail.Case
	meta := []string{
		fmt.Sprintf("Case #%d（%s）", c.Seq, c.ID),
		fmt.Sprintf(uiText(r, "状态：%s ｜ 级别：%s ｜ 需改代码/变更：%t ｜ 排查轮次：%d"), c.Status, c.Severity, c.NeedsCodeChange, c.TurnCount),
		fmt.Sprintf(uiText(r, "来源群：%s（%s）"), nonEmpty(c.ChatName, c.ChatID), c.ChatID),
		fmt.Sprintf(uiText(r, "Service：%s ｜ 站点：%s ｜ 更新：%s"), nonEmpty(c.Service, uiText(r, "待定")), nonEmpty(c.Region, uiText(r, "待定")), fmtTs(c.UpdatedAt)),
	}
	if len(c.BusinessIDs) > 0 {
		meta = append(meta, uiText(r, "业务标识: ")+strings.Join(c.BusinessIDs, ", "))
	}
	if len(c.LogIDs) > 0 {
		meta = append(meta, "Log IDs: "+strings.Join(c.LogIDs, ", "))
	}
	if detail.ReportPath != "" {
		meta = append(meta, uiText(r, "报告路径：")+detail.ReportPath)
	}

	topItems := []wire.Component{
		{Type: wire.ComponentButton, Title: uiText(r, "返回列表"), Action: &wire.Action{ID: "back"}},
	}
	if chatURL := feishuChatApplink(c.ChatID); chatURL != "" {
		topItems = append(topItems, wire.Component{
			Type:  wire.ComponentLink,
			Title: uiText(r, "打开飞书群聊"),
			URL:   chatURL,
		})
	}
	if s.Notice != "" {
		topItems = append(topItems, wire.Component{Type: wire.ComponentText, Text: truncRunes(s.Notice, 600)})
	}
	topItems = append(topItems, wire.Component{Type: wire.ComponentText, Text: strings.Join(meta, "\n")})

	sections := []wire.Section{}
	if len(topItems) > 0 {
		sections = append(sections, wire.Section{Items: topItems})
	}

	if c.RootCause != "" || c.RecommendedAction != "" || c.CorrectionNotes != "" {
		concl := []wire.Component{}
		if c.RootCause != "" {
			concl = append(concl, wire.Component{Type: wire.ComponentText, Text: uiText(r, "根因结论：\n") + truncRunes(c.RootCause, 2000)})
		}
		if c.RecommendedAction != "" {
			concl = append(concl, wire.Component{Type: wire.ComponentText, Text: uiText(r, "建议动作：\n") + truncRunes(c.RecommendedAction, 2000)})
		}
		if c.CorrectionNotes != "" {
			concl = append(concl, wire.Component{Type: wire.ComponentText, Text: uiText(r, "纠偏/结单备注：\n") + truncRunes(c.CorrectionNotes, 1500)})
		}
		sections = append(sections, wire.Section{Title: uiText(r, "核心结论"), Items: concl})
	}

	if bot := a.currentBot(); bot != nil {
		if rounds := bot.roundSection(r, detail); len(rounds.Items) > 0 {
			sections = append(sections, rounds)
		}
	}
	statusBtns := []wire.Component{}
	if c.Status != "verified" {
		statusBtns = append(statusBtns, wire.Component{
			Type:   wire.ComponentButton,
			Title:  uiText(r, "标记已验证"),
			Action: &wire.Action{ID: actionID("set_verified:", c.ID)},
		})
	}
	if c.Status != "closed" {
		statusBtns = append(statusBtns, wire.Component{
			Type:   wire.ComponentButton,
			Title:  uiText(r, "标记已闭环"),
			Action: &wire.Action{ID: actionID("set_closed:", c.ID)},
		})
	} else {
		statusBtns = append(statusBtns, wire.Component{
			Type:   wire.ComponentButton,
			Title:  uiText(r, "重新打开"),
			Action: &wire.Action{ID: actionID("set_open:", c.ID)},
		})
	}
	if c.Status != "needs_correction" {
		statusBtns = append(statusBtns, wire.Component{
			Type:   wire.ComponentButton,
			Title:  uiText(r, "标为待纠偏"),
			Action: &wire.Action{ID: actionID("set_corr:", c.ID)},
		})
	}
	sections = append(sections, wire.Section{Title: uiText(r, "状态流转"), Items: statusBtns})

	if len(detail.Runs) > 0 {
		runRows := make([]wire.Component, 0, len(detail.Runs))
		for _, run := range detail.Runs {
			tone := wire.ToneNeutral
			badge := run.Status
			if bot := a.currentBot(); bot != nil && bot.store != nil {
				if route, e := bot.store.route(run.ID); e == nil && route.waiting {
					badge = uiText(r, "等待排障机")
				}
			}
			switch run.Status {
			case "completed":
				tone = wire.TonePositive
			case "failed":
				tone = wire.ToneDanger
			case "running":
				tone = wire.ToneCaution
			}
			runRows = append(runRows, wire.Component{
				Type:     wire.ComponentRow,
				Icon:     rowIcon(r, "clock"),
				Title:    fmt.Sprintf("%s · %s（%.1fs）", fmtTs(run.StartedAt), nonEmpty(run.SenderName, uiText(r, "触发")), float64(run.DurationMs)/1000.0),
				Subtitle: truncRunes(fmt.Sprintf(uiText(r, "模型：%s ｜ %s"), nonEmpty(run.Model, "-"), nonEmpty(run.Error, run.OutputText)), 150),
				Badge:    &wire.Badge{Text: badge, Tone: tone},
			})
		}
		sections = append(sections, wire.Section{Title: fmt.Sprintf(uiText(r, "排查运行记录（%d）"), len(runRows)), Items: runRows})
	}

	reportSectionIdx := -1
	reportText := ""
	if strings.TrimSpace(detail.ReportMD) != "" {
		reportText = prepareReportMarkdown(detail.ReportMD, 6500)
		if reportText != "" {
			reportSectionIdx = len(sections)
			sections = append(sections, wire.Section{
				Title: uiText(r, "完整诊断报告"),
				Items: []wire.Component{{Type: wire.ComponentMarkdown, Text: reportText}},
			})
		}
	}

	v := &wire.View{
		Title:    truncRunes(fmt.Sprintf("Case #%d · %s", c.Seq, nonEmpty(c.Title, c.ID)), 180),
		State:    ext.EncodeState(s),
		Sections: sections,
	}
	degradeCaseReportIfNeeded(v, reportSectionIdx, reportText, c.Seq, c.ID)
	return v
}

func (a *extensionApp) handleHomeAction(ctx context.Context, r *ext.UIRequest) (*ext.ActionResult, error) {
	var s uiState
	_ = r.DecodeState(&s)
	s.normalize()
	s.Notice = ""

	bot := a.currentBot()
	switch {
	case r.Action == "alerts":
		s = uiState{Tab: "alerts"}
	case r.Action == "home":
		s = uiState{Tab: "action"}
	case r.Action == "switch_tab":
		if v := strings.TrimSpace(r.Values["tab"]); v != "" {
			s.Tab = v
			s.normalize()
		}
		s.Open = ""
	case r.Action == "search":
		s.Q = strings.TrimSpace(r.Values["q"])
	case r.Action == "back":
		s.Open = ""
	case bot != nil && (r.Action == "setup_check" || r.Action == "setup_retry"):
		bot.startChecks(r.Action == "setup_retry")
	case bot != nil && strings.HasPrefix(r.Action, "join:"):
		bot.processJoin(ctx, strings.TrimPrefix(r.Action, "join:"), true)
	case bot != nil && s.Open != "" && strings.HasPrefix(r.Action, "round:"):
		op, id, _ := strings.Cut(strings.TrimPrefix(r.Action, "round:"), ":")
		if err := bot.controlRound(ctx, s.Open, id, op); err != nil {
			s.Notice = uiText(r, "操作未完成，请检查当前轮次和配置。")
		}
	case r.Action == "refresh":
		s.Notice = uiText(r, "已刷新诊断助手实时状态。")
		go a.notifyChanged()
	case r.Action == "policy_add_blocked":
		s.Tab = "policy"
		id, err := sanitizePolicyChatID(r.Values["add_blocked_id"])
		if err != nil {
			s.Notice = uiText(r, "添加黑名单失败：") + err.Error()
		} else {
			note := sanitizePolicyItem(r.Values["add_blocked_note"], maxPolicyNoteRunes)
			if _, _, err := applyPolicyUpdate(a.currentPolicyLoader(), policyUpdateReq{
				AddBlockedChats: []policyChatEntry{{ID: id, Note: note}},
			}); err != nil {
				s.Notice = uiText(r, "保存黑名单失败：") + err.Error()
			} else {
				s.Notice = fmt.Sprintf(uiText(r, "已将群 %s 加入黑名单并热生效。"), id)
				go a.notifyChanged()
			}
		}
	case strings.HasPrefix(r.Action, "policy_rm_blocked:"):
		s.Tab = "policy"
		id := strings.TrimPrefix(r.Action, "policy_rm_blocked:")
		if _, _, err := applyPolicyUpdate(a.currentPolicyLoader(), policyUpdateReq{
			RemoveBlockedChatIDs: []string{id},
		}); err != nil {
			s.Notice = uiText(r, "移除黑名单失败：") + err.Error()
		} else {
			s.Notice = fmt.Sprintf(uiText(r, "已将群 %s 移出黑名单并热生效。"), id)
			go a.notifyChanged()
		}
	case r.Action == "policy_add_allowed":
		s.Tab = "policy"
		id, err := sanitizePolicyChatID(r.Values["add_allowed_id"])
		if err != nil {
			s.Notice = uiText(r, "添加白名单失败：") + err.Error()
		} else {
			note := sanitizePolicyItem(r.Values["add_allowed_note"], maxPolicyNoteRunes)
			cp, _, err := applyPolicyUpdate(a.currentPolicyLoader(), policyUpdateReq{
				AddAllowedChats: []policyChatEntry{{ID: id, Note: note}},
			})
			if err != nil {
				s.Notice = uiText(r, "保存白名单失败：") + err.Error()
			} else if blocked, _ := cp.CheckChatBlocked("", id); blocked {
				s.Notice = fmt.Sprintf(uiText(r, "已将群 %s 加入白名单，但该群仍在黑名单中（黑名单优先拦截）。"), id)
				go a.notifyChanged()
			} else {
				s.Notice = fmt.Sprintf(uiText(r, "已将群 %s 加入白名单并热生效。"), id)
				go a.notifyChanged()
			}
		}
	case strings.HasPrefix(r.Action, "policy_rm_allowed:"):
		s.Tab = "policy"
		id := strings.TrimPrefix(r.Action, "policy_rm_allowed:")
		if _, _, err := applyPolicyUpdate(a.currentPolicyLoader(), policyUpdateReq{
			RemoveAllowedChatIDs: []string{id},
		}); err != nil {
			s.Notice = uiText(r, "移除白名单失败：") + err.Error()
		} else {
			s.Notice = fmt.Sprintf(uiText(r, "已将群 %s 移出白名单并热生效。"), id)
			go a.notifyChanged()
		}
	case r.Action == "policy_save_filters":
		s.Tab = "policy"
		kw := parsePolicyListText(r.Values["blocked_chat_keywords"])
		senderNames := parsePolicyListText(r.Values["ignore_sender_names"])
		senderIDs := parsePolicyListText(r.Values["ignore_sender_ids"])
		markers := parsePolicyListText(r.Values["ignore_text_markers"])
		prefs := r.Values["routing_preferences"]
		if _, _, err := applyPolicyUpdate(a.currentPolicyLoader(), policyUpdateReq{
			SetBlockedKeywords:   &kw,
			SetIgnoreSenderNames: &senderNames,
			SetIgnoreSenderIDs:   &senderIDs,
			SetIgnoreTextMarkers: &markers,
			RoutingPreferences:   &prefs,
		}); err != nil {
			s.Notice = uiText(r, "保存过滤词表与倾向失败：") + err.Error()
		} else {
			s.Notice = uiText(r, "已保存过滤词表与 Agent 倾向，并立即热生效。")
			go a.notifyChanged()
		}
	case strings.HasPrefix(r.Action, "open:"):
		s.Open = strings.TrimPrefix(r.Action, "open:")
	case strings.HasPrefix(r.Action, "set_verified:"):
		id := strings.TrimPrefix(r.Action, "set_verified:")
		if bot == nil {
			s.Notice = uiText(r, "更新失败：插件未初始化")
		} else if _, err := bot.SetCaseStatus(id, "verified", ""); err != nil {
			s.Notice = uiText(r, "更新失败：") + err.Error()
		} else {
			s.Notice = uiText(r, "已将 Case 标记为已验证（verified）。")
			go a.notifyChanged(id)
		}
	case strings.HasPrefix(r.Action, "set_closed:"):
		id := strings.TrimPrefix(r.Action, "set_closed:")
		if bot == nil {
			s.Notice = uiText(r, "更新失败：插件未初始化")
		} else if _, err := bot.SetCaseStatus(id, "closed", ""); err != nil {
			s.Notice = uiText(r, "更新失败：") + err.Error()
		} else {
			s.Notice = uiText(r, "已将 Case 标记为已闭环（closed）。")
			go a.notifyChanged(id)
		}
	case strings.HasPrefix(r.Action, "set_open:"):
		id := strings.TrimPrefix(r.Action, "set_open:")
		if bot == nil {
			s.Notice = uiText(r, "更新失败：插件未初始化")
		} else if _, err := bot.SetCaseStatus(id, "open", ""); err != nil {
			s.Notice = uiText(r, "更新失败：") + err.Error()
		} else {
			s.Notice = uiText(r, "已重新打开 Case（open）。")
			go a.notifyChanged(id)
		}
	case strings.HasPrefix(r.Action, "set_corr:"):
		id := strings.TrimPrefix(r.Action, "set_corr:")
		if bot == nil {
			s.Notice = uiText(r, "更新失败：插件未初始化")
		} else if _, err := bot.SetCaseStatus(id, "needs_correction", ""); err != nil {
			s.Notice = uiText(r, "更新失败：") + err.Error()
		} else {
			s.Notice = uiText(r, "已标记为待纠偏（needs_correction）。")
			go a.notifyChanged(id)
		}
	}

	r.State = ext.EncodeState(s)
	v, err := a.renderHome(ctx, r)
	if err != nil {
		return nil, err
	}
	return &ext.ActionResult{View: v}, nil
}

func (a *extensionApp) renderOverviewCard(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	bot := a.currentBot()
	store := a.currentStore()
	if bot == nil || store == nil {
		return &wire.View{
			Title: uiText(r, "诊断助手值班"),
			Sections: []wire.Section{{
				Items: []wire.Component{{
					Type: wire.ComponentText,
					Text: uiText(r, "诊断助手纯 Go 插件初始化中…"),
				}},
			}},
		}, nil
	}

	health := bot.Health()
	_, active, actionableCount, _ := store.caseCounts()
	actionable, _ := store.searchCases(caseFilter{Actionable: true}, 3, nil)

	connText := uiText(r, "重连中")
	if health.Bot.Connected {
		connText = uiText(r, "在线")
	}
	summary := fmt.Sprintf(uiText(r, "%s · 活跃 %d ｜ 需改码 %d ｜ 纯 Go 内置"), connText, active, actionableCount)

	items := []wire.Component{
		{Type: wire.ComponentText, Text: summary},
	}
	for _, c := range actionable {
		items = append(items, wire.Component{
			Type:     wire.ComponentRow,
			Icon:     rowIcon(r, "shield"),
			Title:    truncRunes(fmt.Sprintf("#%d %s", c.Seq, nonEmpty(c.Title, c.ChatName)), 80),
			Subtitle: truncRunes(nonEmpty(c.RootCause, c.Summary), 100),
			Badge:    &wire.Badge{Text: c.Severity, Tone: wire.ToneCaution},
		})
	}
	return &wire.View{
		Title:    uiText(r, "诊断助手值班"),
		Sections: []wire.Section{{Items: items}},
	}, nil
}

func renderAlertList(r *ext.UIRequest, b *feishuBot) wire.Section {
	section := wire.Section{Title: uiText(r, "最近 50 个告警实例")}
	if b == nil || b.store == nil {
		section.Items = []wire.Component{{Type: wire.ComponentText, Text: uiText(r, "诊断助手尚未就绪")}}
		return section
	}
	alerts, err := b.store.ListAlerts("", 50)
	if err != nil {
		section.Items = []wire.Component{{Type: wire.ComponentText, Text: uiText(r, "读取告警失败，请刷新重试")}}
		return section
	}
	for _, a := range alerts {
		if len(b.alertGroups[a.ChatID]) == 0 || b.isChatBlocked(a.ChatID) {
			continue
		}
		status := uiText(r, "仅记录")
		tone := wire.ToneNeutral
		if a.Notified {
			status = uiText(r, "已通知主对话")
			tone = wire.ToneCaution
		}
		if a.CaseID != "" {
			status = uiText(r, "已建单")
		}
		info := []string{nonEmpty(a.Severity, uiText(r, "未分级")), fmtTs(a.CreatedAt), fmt.Sprintf(uiText(r, "%d 张卡片"), a.Count)}
		if a.Status == "recovered" {
			status = uiText(r, "已恢复")
			tone = wire.TonePositive
			if a.RecoveredAt > a.CreatedAt {
				info = append(info, uiText(r, "持续 ")+(time.Duration(a.RecoveredAt-a.CreatedAt)*time.Millisecond).Round(time.Second).String())
			}
		}
		row := wire.Component{Type: wire.ComponentRow, Title: truncRunes(nonEmpty(a.Summary, a.ID), 90), Badge: &wire.Badge{Text: status, Tone: tone}}
		if a.CaseID != "" {
			row.Action = &wire.Action{ID: actionID("open:", a.CaseID)}
			info = append(info, uiText(r, "查看排查记录"))
		}
		row.Subtitle = truncRunes(strings.Join(append(info, a.ID), " · "), 180)
		section.Items = append(section.Items, row)
	}
	if len(section.Items) == 0 {
		section.Items = []wire.Component{{Type: wire.ComponentText, Text: uiText(r, "尚无告警。请在扩展设置中配置告警群和可信告警机器人。")}}
	}
	section.Items = append(section.Items, wire.Component{Type: wire.ComponentButton, Title: uiText(r, "刷新告警"), Action: &wire.Action{ID: "refresh"}})
	return section
}
