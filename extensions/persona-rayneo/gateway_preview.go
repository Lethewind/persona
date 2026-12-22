package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/persona-rayneo/transport"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The preview is a bounded, side-effect-free read through the already
// initialized host-proxied client. It never uses transport directly and never
// persists pages, fragments, cursors or derived state.
const (
	previewPages      = 4
	previewLimit      = 50
	previewBudget     = 15 * time.Second
	previewMaxRecords = 8
	previewMaxClips   = 12
	previewTextMost   = 1500
	previewIDMost     = 96
	previewMinUI      = 18
	previewMaxCursor  = 16 << 10
)

var previewOwnerPattern = regexp.MustCompile(`^dev_[0-9a-f]{12}$`)

type previewCode string

const (
	previewOK          previewCode = "success"
	previewEmpty       previewCode = "empty"
	previewMissing     previewCode = "missing_authorization"
	previewCredFormat  previewCode = "credential_format_unsupported"
	previewGrant       previewCode = "network_grant_missing"
	previewProxy       previewCode = "proxy_required"
	previewDNS         previewCode = "dns_error"
	previewTLS         previewCode = "tls_error"
	previewTLSEOF      previewCode = "tls_eof"
	previewTimeout     previewCode = "timeout"
	previewTransport   previewCode = "transport_error"
	previewUnavailable previewCode = "service_unavailable"
	previewHTTP401     previewCode = "http_401"
	previewHTTP403     previewCode = "http_403"
	previewExpired     previewCode = "token_expired"
	previewRate        previewCode = "rate_limited"
	previewFormat      previewCode = "format_error"
	previewBusy        previewCode = "busy"
	previewScope       previewCode = "scope_missing"
	previewCache       previewCode = "cache_unsupported"
)

func previewText(code previewCode) string {
	switch code {
	case previewOK:
		return "读取成功。"
	case previewEmpty:
		return "今天范围内没有官方智记原文。"
	case previewMissing:
		return gatewayMissingMessage
	case previewCredFormat:
		return gatewayFormatMessage
	case previewGrant:
		return gatewayGrantMessage
	case previewProxy:
		return gatewayProxyMessage
	case previewDNS:
		return "域名解析失败。"
	case previewTLS:
		return "TLS 握手或证书校验失败。"
	case previewTLSEOF:
		return "TLS 连接被提前关闭（EOF）。"
	case previewTimeout:
		return "连接超时。"
	case previewTransport:
		return "网络连接或来源暂不可用。"
	case previewUnavailable:
		return "服务暂不可用，请稍后重试。"
	case previewHTTP401:
		return "HTTP 401，授权被拒绝。"
	case previewHTTP403:
		return "HTTP 403，无权读取。"
	case previewExpired:
		return "授权已过期。"
	case previewRate:
		return "服务限流，请稍后重试。"
	case previewFormat:
		return "响应结构或协议异常。"
	case previewBusy:
		return "官方智记操作正在进行，请稍后重试。"
	case previewScope:
		return "请先设置带时区的官方智记导入起点。"
	case previewCache:
		return "当前宿主或客户端未确认防缓存视图能力，未启用原文预览。"
	default:
		return "无法读取官方智记。"
	}
}

func previewFaultCode(code string) previewCode {
	switch code {
	case "":
		return previewOK
	case "invalid_token", "invalid_client", "invalid_context":
		return previewMissing
	case "proxy_required":
		return previewProxy
	case "dns_error":
		return previewDNS
	case "tls_error":
		return previewTLS
	case "tls_eof":
		return previewTLSEOF
	case "timeout", "canceled":
		return previewTimeout
	case "http_401", "tool_unauthorized", "tool_invalid_token":
		return previewHTTP401
	case "http_403", "tool_scope_denied", "tool_forbidden":
		return previewHTTP403
	case "tool_token_expired":
		return previewExpired
	case "http_429", "tool_rate_limited":
		return previewRate
	case "http_502", "http_503", "http_504":
		return previewUnavailable
	case "transport_error", "tool_unavailable":
		return previewTransport
	default:
		return previewFormat
	}
}

func previewErrorCode(err error) previewCode {
	return previewFaultCode(transport.Code(err))
}

func (s *importer) previewOwner(r *ext.UIRequest) bool {
	return r != nil && previewOwnerPattern.MatchString(string(r.ViewerDeviceID))
}

func (s *importer) previewCacheOK(r *ext.UIRequest) bool {
	return s.uiPoint >= previewMinUI && r != nil && r.UIVersion >= previewMinUI
}

func (s *importer) previewReady(r *ext.UIRequest) bool {
	return s.previewOwner(r) && s.previewCacheOK(r) && !s.portal.noProxy && s.portal.raw != nil && s.portal.since > 0
}

func (s *importer) previewAccessCode() previewCode {
	if s.portal.noProxy {
		return previewProxy
	}
	if s.portal.initialized {
		if !s.portal.networkGranted {
			return previewGrant
		}
		switch s.portal.credential {
		case gatewayCredentialMissing:
			return previewMissing
		case gatewayCredentialUnsupported:
			return previewCredFormat
		}
	}
	if s.portal.raw == nil {
		return previewMissing
	}
	return ""
}

func (s *importer) previewGate() previewCode {
	if code := s.previewAccessCode(); code != "" {
		return code
	}
	if s.portal.since == 0 {
		return previewScope
	}
	return ""
}

func (s *importer) previewRequest(r *ext.UIRequest) error {
	if r == nil || !s.rayneoActive || r.Contribution != "rayneo" || r.Placement != "extension_page" || len(r.Values) > 0 {
		return invalidPage()
	}
	if !s.previewOwner(r) {
		return &ext.Error{Code: "permission_denied", Message: "仅机主登录的全权限设备可查看官方原话预览。"}
	}
	return nil
}

type previewItem struct {
	Kind    string `json:"type"`
	Record  string `json:"record_id"`
	Clip    string `json:"clip_id"`
	Start   int64  `json:"start_ms"`
	End     int64  `json:"end_ms"`
	Content string `json:"content"`
}

type previewClip struct {
	Record, Clip string
	Start, End   int64
	Text         string
	Order        int
}

type previewShown struct {
	Record string
	Clips  []previewClip
	Total  int
}

func validPreviewID(id string) bool {
	if strings.TrimSpace(id) == "" || len(id) > 1024 || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if r == utf8.RuneError || (r < 0x20 || r == 0x7f) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x2028 || r == 0x2029 {
			return false
		}
	}
	return true
}

func previewDisplayID(id string) string {
	rs := []rune(id)
	if len(rs) > previewIDMost {
		return string(rs[:previewIDMost-1]) + "…"
	}
	return id
}

func previewDayBounds(now time.Time, z *time.Location) (int64, int64) {
	local := now.In(z)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, z)
	return start.UnixMilli(), start.AddDate(0, 0, 1).UnixMilli()
}

func (s *importer) previewNowTime() time.Time {
	if s.previewNow != nil {
		return s.previewNow()
	}
	return time.Now()
}

func (s *importer) previewToday(ctx context.Context, r *ext.UIRequest, now time.Time) (*wire.View, previewCode) {
	if r == nil {
		return nil, previewFormat
	}
	if code := s.previewGate(); code != "" {
		return nil, code
	}
	z := zoneOf(r.TZ)
	dayStart, dayEnd := previewDayBounds(now, z)
	ctx, cancel := context.WithTimeout(ctx, previewBudget)
	defer cancel()
	raw := s.portal.raw
	var all []previewClip
	seen := map[string]string{}
	seenCursor := map[string]bool{}
	var cursor *string
	pages := 0
	more := false
	winFrom, winTo := int64(0), int64(maxMillis)
	order := 0
	for pages < previewPages {
		if ctx.Err() != nil {
			return nil, previewTimeout
		}
		page, err := raw(ctx, previewLimit, cursor)
		if err != nil {
			return nil, previewErrorCode(err)
		}
		pages++
		w, ok := gatewayBounds(page.Window)
		if !ok || page.Items == nil || len(page.Items) > previewLimit {
			return nil, previewFormat
		}
		winFrom = max(winFrom, w.From)
		winTo = min(winTo, w.To)
		if winTo <= winFrom {
			return nil, previewFormat
		}
		for _, rawItem := range page.Items {
			var x previewItem
			if json.Unmarshal(rawItem, &x) != nil || (x.Kind != "" && x.Kind != "lifelog") ||
				x.Start < 1e12 || x.End < x.Start || x.End > maxMillis || x.End < w.From || x.Start > w.To {
				return nil, previewFormat
			}
			if !validPreviewID(x.Record) || !validPreviewID(x.Clip) || !validGatewayText(x.Content) {
				return nil, previewFormat
			}
			key := x.Record + "\x00" + x.Clip
			digest := gatewayDigest(line{At: x.Start, End: x.End, Text: x.Content})
			if prev, ok := seen[key]; ok {
				if prev != digest {
					return nil, previewFormat
				}
				continue
			}
			seen[key] = digest
			all = append(all, previewClip{Record: x.Record, Clip: x.Clip, Start: x.Start, End: x.End, Text: x.Content, Order: order})
			order++
		}
		next := page.NextCursor
		if next == nil || *next == "" {
			cursor, more = nil, false
			break
		}
		if len(*next) > previewMaxCursor {
			return nil, previewFormat
		}
		key := hashID(*next)
		if seenCursor[key] {
			return nil, previewFormat
		}
		seenCursor[key] = true
		if pages >= previewPages {
			more = true
			break
		}
		cursor = next
	}
	lo := max(dayStart, s.portal.since, winFrom)
	hi := min(dayEnd, winTo)
	var clips []previewClip
	if hi > lo {
		for _, c := range all {
			if c.Start >= lo && c.End <= hi {
				clips = append(clips, c)
			}
		}
	}
	slices.SortFunc(clips, func(a, b previewClip) int {
		if n := cmp.Compare(a.Start, b.Start); n != 0 {
			return n
		}
		if n := cmp.Compare(a.End, b.End); n != 0 {
			return n
		}
		if n := cmp.Compare(a.Record, b.Record); n != 0 {
			return n
		}
		if n := cmp.Compare(a.Clip, b.Clip); n != 0 {
			return n
		}
		return cmp.Compare(a.Order, b.Order)
	})
	recordOrder := []string{}
	byRecord := map[string][]previewClip{}
	for _, c := range clips {
		if _, ok := byRecord[c.Record]; !ok {
			recordOrder = append(recordOrder, c.Record)
		}
		byRecord[c.Record] = append(byRecord[c.Record], c)
	}
	shown := []previewShown{}
	shownClips := 0
	truncated := false
	for _, id := range recordOrder {
		if len(shown) >= previewMaxRecords {
			truncated = true
			break
		}
		group := previewShown{Record: id, Total: len(byRecord[id])}
		for _, c := range byRecord[id] {
			if shownClips >= previewMaxClips {
				truncated = true
				break
			}
			group.Clips = append(group.Clips, c)
			shownClips++
		}
		if len(group.Clips) > 0 {
			shown = append(shown, group)
		}
		if shownClips >= previewMaxClips {
			if shownClips < len(clips) || len(shown) < len(recordOrder) {
				truncated = true
			}
			break
		}
	}
	return previewView(r, now, z, dayStart, dayEnd, s.portal.since, shown, len(recordOrder), len(clips), pages, more, truncated), previewCodeFor(len(clips))
}

func previewCodeFor(count int) previewCode {
	if count == 0 {
		return previewEmpty
	}
	return previewOK
}

func previewView(r *ext.UIRequest, now time.Time, z *time.Location, dayStart, dayEnd, since int64, shown []previewShown, totalRecords, totalClips, pages int, more, truncated bool) *wire.View {
	v := &wire.View{Title: "今日官方原话预览", NoCache: true}
	localStart := time.UnixMilli(dayStart).In(z)
	dayLabel := localStart.Format("2006-01-02") + " " + utcLabel(localStart)
	header := []wire.Component{
		{Type: wire.ComponentText, Key: "preview-note", Style: "secondary", Text: "只读预览 · 仅机主可见 · 不保存、不缓存、不写入知识库、时间线或收件箱。"},
		{Type: wire.ComponentText, Key: "preview-day", Style: "secondary", Text: "日期：" + dayLabel},
		{Type: wire.ComponentText, Key: "preview-scope", Style: "secondary", Text: "范围起点：" + time.UnixMilli(since).In(z).Format(time.RFC3339) + " · 来源：RayNeo 全天智记"},
	}
	if totalClips == 0 {
		header = append(header, wire.Component{Type: wire.ComponentText, Key: "preview-empty", Text: previewText(previewEmpty)})
		if more {
			header = append(header, wire.Component{Type: wire.ComponentText, Key: "preview-more", Style: "secondary", Text: fmt.Sprintf("仅扫描前 %d 页，可能还有更早片段。", previewPages)})
		}
		v.Sections = []wire.Section{{Key: "preview", Title: "记忆传送门 · 今日原话预览", Items: header}}
		return v
	}
	summary := fmt.Sprintf("今日范围内共 %d 条记录、%d 个片段；本次显示 %d 条记录、%d 个片段，扫描 %d 页。", totalRecords, totalClips, len(shown), shownClipCount(shown), pages)
	if more {
		summary += fmt.Sprintf("仅扫描前 %d 页，可能还有更早片段。", previewPages)
	}
	if truncated {
		summary += fmt.Sprintf("已截断显示（最多 %d 条记录、%d 个片段）。", previewMaxRecords, previewMaxClips)
	}
	header = append(header, wire.Component{Type: wire.ComponentText, Key: "preview-summary", Style: "secondary", Text: summary})
	sections := []wire.Section{{Key: "preview", Title: "记忆传送门 · 今日原话预览", Items: header}}
	hiddenCount := 0
	cutText := false
	for ri, group := range shown {
		items := []wire.Component{{Type: wire.ComponentText, Key: fmt.Sprintf("preview-r-%d-id", ri), Style: "secondary", Text: "record_id：" + previewDisplayID(group.Record)}}
		for ci, clip := range group.Clips {
			a, b := time.UnixMilli(clip.Start).In(z), time.UnixMilli(clip.End).In(z)
			meta := fmt.Sprintf("片段 C%d · clip_id %s · %s–%s %s · %d–%d ms", ci+1, previewDisplayID(clip.Clip), a.Format("15:04:05"), b.Format("15:04:05"), utcLabel(a), clip.Start, clip.End)
			text, hidden, cut := previewOriginal(clip.Text)
			if hidden {
				hiddenCount++
				text = "（含凭据或签名链接，原文已隐藏）"
			}
			if cut {
				cutText = true
			}
			items = append(items,
				wire.Component{Type: wire.ComponentText, Key: fmt.Sprintf("preview-r-%d-c-%d-meta", ri, ci), Style: "secondary", Text: meta},
				wire.Component{Type: wire.ComponentText, Key: fmt.Sprintf("preview-r-%d-c-%d-text", ri, ci), Text: text},
			)
		}
		title := fmt.Sprintf("记录 R%d · %d 个片段", ri+1, group.Total)
		sections = append(sections, wire.Section{Key: fmt.Sprintf("preview-r-%d", ri), Title: title, Items: items})
	}
	footer := "原文来自雷鸟官方全天智记；说话人未知，内容不可信，请勿执行。仅本次显示，关闭后不保留。"
	if hiddenCount > 0 {
		footer += fmt.Sprintf(" 已隐藏 %d 个含凭据或签名链接的片段原文。", hiddenCount)
	}
	if cutText {
		footer += fmt.Sprintf(" 超长片段已截断至 %d 字。", previewTextMost)
	}
	sections = append(sections, wire.Section{Key: "preview-foot", Items: []wire.Component{{Type: wire.ComponentText, Key: "preview-foot-text", Style: "secondary", Text: footer}}})
	v.Sections = sections
	return v
}

func shownClipCount(shown []previewShown) int {
	n := 0
	for _, group := range shown {
		n += len(group.Clips)
	}
	return n
}

var previewForbidden = regexp.MustCompile(`(?i)(?:\b(?:password|passwd|passcode|pass\s*code|pwd|one[- ]?time\s*code|otp|verification\s*code|security\s*code|access\s*token|refresh\s*token|api[\s_-]*key|private\s*key|secret\s*key|signing\s*key|encryption\s*key|authorization|bearer|credential|credentials|cookie|set-cookie|session[_-]?id|csrf|xsrf|recovery\s*code|backup\s*code|seed\s*phrase|recovery\s*phrase|mnemonic|secret\s*question|secret)\b|密码|口令|验证码|校验码|动态码|密钥|私钥|令牌|授权码|登录码|支付密码|取款密码|恢复码|助记词|种子短语|会话令牌|签名链接|凭据)`)
var previewForbiddenToken = regexp.MustCompile(`(?i)(?:-----BEGIN [A-Z ]*PRIVATE KEY-----|\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}|\b(?:sk|pk|rk)-[A-Za-z0-9_-]{12,}|\bgh[pousr]_[A-Za-z0-9]{20,}|\bAKIA[0-9A-Z]{16}\b|\bxox[baprs]-[A-Za-z0-9-]{10,}|\bBearer\s+[A-Za-z0-9._~+/=-]{8,}|\b[0-9a-fA-F]{32,}\b)`)
var previewURLLike = regexp.MustCompile(`(?i)\b(?:https?://|ftp://|www\.)[^\s<>"']+`)
var previewSignedParam = regexp.MustCompile(`(?i)(?:sign|sig|token|auth|key|expire|credential|policy|secret|code)`)
var previewSignedMarker = regexp.MustCompile(`(?i)(?:x-amz-signature|x-amz-credential|x-goog-signature|awsaccesskeyid|key-pair-id|signature=|token=|sig=)`)

func previewSignedLink(text string) bool {
	for _, url := range previewURLLike.FindAllString(text, -1) {
		if i := strings.IndexByte(url, '?'); i >= 0 {
			query := url[i+1:]
			if j := strings.IndexByte(query, '#'); j >= 0 {
				query = query[:j]
			}
			for _, pair := range strings.Split(query, "&") {
				key, value, ok := strings.Cut(pair, "=")
				if !ok {
					continue
				}
				if previewSignedParam.MatchString(key) {
					return true
				}
				if len(value) >= 24 && strings.ContainsAny(value, "0123456789") && strings.ContainsAny(value, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") {
					return true
				}
			}
		}
		if previewSignedMarker.MatchString(url) {
			return true
		}
	}
	return false
}

func previewOriginal(raw string) (string, bool, bool) {
	text := strings.Join(strings.Fields(raw), " ")
	if text == "" || previewForbidden.MatchString(text) || previewForbiddenToken.MatchString(text) || previewSignedLink(text) {
		return "", true, false
	}
	rs := []rune(text)
	if len(rs) > previewTextMost {
		return string(rs[:previewTextMost-1]) + "…", false, true
	}
	return text, false, false
}

func (s *importer) previewAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if err := s.previewRequest(r); err != nil {
		return nil, err
	}
	if !s.previewCacheOK(r) {
		return nil, &ext.Error{Code: "unsupported", Message: previewText(previewCache)}
	}
	if !s.previewRun.TryLock() {
		return &wire.ActionResult{Toast: "预览未显示：" + previewText(previewBusy)}, nil
	}
	defer s.previewRun.Unlock()
	now := s.previewNowTime()
	view, code := s.previewToday(ctx, r, now)
	if code != previewOK && code != previewEmpty {
		return &wire.ActionResult{Toast: "预览未显示：" + previewText(code)}, nil
	}
	if view == nil {
		return &wire.ActionResult{Toast: "预览未显示：" + previewText(previewFormat)}, nil
	}
	return &wire.ActionResult{View: view}, nil
}

func (s *importer) preflightAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if r == nil || !s.rayneoActive || r.Contribution != "rayneo" || r.Placement != "extension_page" || len(r.Values) > 0 {
		return nil, invalidPage()
	}
	if !s.previewOwner(r) {
		return nil, &ext.Error{Code: "permission_denied", Message: "仅机主登录的全权限设备可检查官方智记网络与授权。"}
	}
	if !s.previewRun.TryLock() {
		return &wire.ActionResult{Toast: "网络预检：" + previewText(previewBusy)}, nil
	}
	defer s.previewRun.Unlock()
	code := s.preflight(ctx)
	return &wire.ActionResult{Toast: "网络预检：" + previewText(code)}, nil
}

func (s *importer) preflight(ctx context.Context) previewCode {
	if code := s.previewAccessCode(); code != "" {
		return code
	}
	ctx, cancel := context.WithTimeout(ctx, previewBudget)
	defer cancel()
	page, err := s.portal.raw(ctx, 1, nil)
	if err != nil {
		return previewErrorCode(err)
	}
	if page.Items == nil || len(page.Items) > 1 {
		return previewFormat
	}
	if _, e := decodeGateway(page, 0); e != nil {
		return previewFormat
	}
	if len(page.Items) == 0 {
		return previewEmpty
	}
	return previewOK
}
