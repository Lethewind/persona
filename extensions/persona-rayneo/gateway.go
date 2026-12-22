package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-rayneo/transport"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const gatewayHost = "memory-mcp.rayneo.cn"
const gatewayPages = 12

const (
	gatewayCredentialMissingCode = "gateway_credential_missing"
	gatewayCredentialFormatCode  = "gateway_credential_format"
	gatewayNetworkGrantCode      = "gateway_network_grant"
	gatewayProxyMissingCode      = "gateway_proxy_missing"

	gatewayMissingMessage = "尚未设置记忆传送门加密令牌。"
	gatewayFormatMessage  = "记忆传送门令牌格式无法识别，未发起连接。请检查加密令牌栏中的填写格式。"
	gatewayGrantMessage   = "未获得雷鸟域名 memory-mcp.rayneo.cn 的网络权限。"
	gatewayProxyMessage   = "缺少或绕过了中枢网络代理，未发起连接。"
)

var preciseTime = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,3})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

type gatewayClient func(context.Context, int, *string) (transport.Page, *ext.Error)
type gatewayRawClient func(context.Context, int, *string) (transport.Page, error)
type gateway struct {
	run            sync.Mutex
	client         gatewayClient
	raw            gatewayRawClient
	noProxy        bool
	kb, scheduled  bool
	initialized    bool
	networkGranted bool
	credential     gatewayCredentialState
	since          int64
	cursor         *string         // opaque session material never goes to disk
	consumed       map[string]bool // cursor hashes for this walk, never on disk
	halt           bool
	retryDelay     time.Duration
}
type gatewayStatus struct {
	Blocked        bool
	Failures       int
	Next, Last     time.Time
	Records, Clips int
	Quarantined    int
	Oversized      int
	Partial        bool
}

func (s *importer) setupGateway(in *ext.Init) {
	s.portal = gateway{}
	g := &s.portal
	g.initialized = true
	g.kb = slices.Contains(in.Granted.Hub, "kb.write")
	g.noProxy = !transport.HostProxyReady()
	g.scheduled = in.On("schedules", "gateway")
	g.networkGranted = slices.Contains(in.Granted.Network, gatewayHost)
	value := strings.TrimSpace(s.cfg.GatewaySince)
	if at, err := time.Parse(time.RFC3339Nano, value); err == nil && at.UnixMilli() > 0 && preciseTime.MatchString(value) && !strings.HasSuffix(value, "-00:00") {
		g.since = at.UnixMilli()
	}
	token, credential := parseGatewayCredential(in.Secrets["gateway_token"])
	g.credential = credential
	if g.networkGranted && credential == gatewayCredentialOK {
		if c, err := transport.New(token); err == nil {
			g.raw = c.List
			g.client = func(ctx context.Context, n int, cursor *string) (transport.Page, *ext.Error) {
				page, err := c.List(ctx, n, cursor)
				if err != nil {
					g.retryDelay = transport.RetryDelay(err)
					return transport.Page{}, gatewayFault(err)
				}
				return page, nil
			}
		} else {
			g.credential = gatewayCredentialUnsupported
		}
	}
}
func (s *importer) gatewayBase() string {
	if !filepath.IsAbs(s.dir) {
		return ""
	}
	return filepath.Join(s.dir, "gateway-v1")
}
func (s *importer) statusPath() string { return filepath.Join(s.dir, "gateway-health.json") }
func (s *importer) loadHealth() (gatewayStatus, bool) {
	var st gatewayStatus
	if s.gatewayBase() == "" {
		return st, false
	}
	info, err := os.Lstat(s.statusPath())
	if errors.Is(err, os.ErrNotExist) {
		return st, true
	}
	ok := err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0077 == 0 && readPrivate(s.statusPath(), &st) && st.Failures >= 0 && st.Failures <= 6 && st.Oversized >= 0
	return st, ok
}
func (s *importer) gatewaySetup(check bool) (string, string) {
	if s.gatewayBase() == "" {
		return "gateway_setup", "插件数据目录不可用。"
	}
	if s.portal.initialized {
		switch {
		case !s.portal.networkGranted:
			return gatewayNetworkGrantCode, gatewayGrantMessage
		case s.portal.credential == gatewayCredentialMissing:
			return gatewayCredentialMissingCode, gatewayMissingMessage
		case s.portal.credential == gatewayCredentialUnsupported:
			return gatewayCredentialFormatCode, gatewayFormatMessage
		case s.portal.client == nil:
			return gatewayCredentialFormatCode, gatewayFormatMessage
		}
	} else if s.portal.client == nil {
		return "gateway_setup", "请检查记忆传送门加密令牌和雷鸟域名权限。"
	}
	if check {
		return "", ""
	}
	switch {
	case !s.cfg.Gateway:
		return "gateway_setup", "官方导入已关闭。"
	case s.portal.since == 0:
		return "gateway_setup", "请设置精确到毫秒或秒、带时区的导入起点。"
	case !s.portal.kb || s.host == nil || s.host == (*ext.Hub)(nil):
		return "gateway_setup", "缺少敏感知识库写入权限。"
	}
	return "", ""
}
func (s *importer) gatewayReady(check bool) string {
	_, message := s.gatewaySetup(check)
	return message
}

// tagSyncPrereqMissing explains why tagged projection cannot run even after a
// valid release. It mirrors every non-tag condition in contextEnabled so the
// settings page never claims "released" while sync prerequisites are missing.
func (s *importer) tagSyncPrereqMissing() string {
	switch {
	case !s.cfg.Gateway:
		return "官方导入已关闭。"
	case s.gatewayBase() == "":
		return "插件数据目录不可用。"
	case s.portal.since <= 0:
		return "尚未设置有效的官方智记导入起点。"
	case s.portal.noProxy:
		return gatewayProxyMessage
	case s.portal.client == nil:
		if _, msg := s.gatewaySetup(true); msg != "" {
			return msg
		}
		return "官方连接尚未就绪。"
	case !s.portal.kb:
		return "缺少敏感知识库写入权限。"
	case !s.statusEnabled:
		return "收件箱状态不可用。"
	}
	return ""
}

// tagSetupStage returns one mutually exclusive settings-page state and its
// explanation. The setup card itself is deliberately static and truthful in
// every stage; live transfer state belongs here, not on a replayed card.
func (s *importer) tagSetupStage() (string, string) {
	if !s.cfg.GatewayTagSetup && !s.cfg.GatewayTagRelease && !s.cfg.GatewayTaggedInbox {
		return "", ""
	}
	if !s.tagSetupActive() {
		return "not_established", "带标签接入状态尚未建立：当前不传送真实片段。请先开启并保存第一阶段接入检查，待授权主管核验读回后，再开启独立同意并显式放行。"
	}
	if !s.tagContextReady() {
		return "waiting", "接入检查已建立，尚未放行：当前不传送真实片段。请先开启带专属标签真实片段的独立同意，并在授权主管核验读回后显式放行。"
	}
	if !s.contextEnabled() {
		reason := s.tagSyncPrereqMissing()
		if reason == "" {
			reason = "同步前提未满足。"
		}
		return "missing_prereq", "两阶段已放行，但缺少同步前提，当前不传送真实片段：" + reason
	}
	st, ok := s.loadHealth()
	if !ok {
		return "paused", "两阶段已放行，但同步状态文件异常，已暂停传送真实片段，请检查同步状态。"
	}
	if st.Blocked {
		return "paused", "两阶段已放行，但授权失效或权限不足，同步已暂停，当前不传送真实片段。更新密钥后请验证连接。"
	}
	return "released", "两阶段已放行且独立同意已开启：之后新产生的最小连续原话片段（可能不是完整原话）会带专属标签进入普通收件箱，可能由已配置的云端分拣模型处理并产生费用，触发通知、外部监视投递、任务链接、宿主标签策略或自动处理；插件不调用模型、不执行内容，提示文字和禁回复不能阻止这些宿主动作；首次入箱前无法确定对象的取消或改期会暂缓受影响旧片段，明确无关对象保持独立；已入箱或已交接副本无法撤回，关闭不撤回已入箱副本。插件无法读取收件箱策略，主管核验与宿主检查不是原子事务。"
}

func (s *importer) gatewaySection(reqs ...*ext.UIRequest) wire.Section {
	var r *ext.UIRequest
	if len(reqs) > 0 {
		r = reqs[0]
	}
	note := s.gatewayReady(false)
	if note == "" {
		if s.portal.noProxy {
			note = gatewayProxyMessage
		} else {
			mode := "手动导入"
			if s.portal.scheduled && s.cfg.GatewayPeriodic {
				mode = "每 5 分钟检查"
			}
			note = mode + "。从 " + strings.TrimSpace(s.cfg.GatewaySince) + " 起，只保存官方全天智记转写。智记页显示官方来源。"
			if s.cfg.Import {
				note += " 设备转写也已开启，同一段内容可能分别保存两份。"
			}
		}
	}
	if s.cfg.GatewayInbox {
		note += " 本预览候选暂不启用官方智记收件箱投递，已忽略该开关；原有设备跟进不受影响。"
	}
	if s.cfg.GatewayContextInbox {
		note += " 本版本暂不启用旧的收件箱逐字片段开关，已忽略该开关；旧开关不能启用带专属标签的新路径。旧独立同意说明保留：最小连续原话片段可能不是完整原话，无法安全保留完整分句时弃权；关闭不撤回已入箱副本。"
	}
	tagStage, tagNote := s.tagSetupStage()
	if tagStage != "" {
		if tagStage == "missing_prereq" {
			if reason := s.tagSyncPrereqMissing(); reason != "" && strings.Contains(note, reason) {
				tagNote = "两阶段已放行，但缺少同步前提，当前不传送真实片段。"
			}
		}
		if tagNote != "" {
			note += " " + tagNote
		}
	}
	if s.portal.noProxy && s.portal.client != nil && !strings.Contains(note, gatewayProxyMessage) {
		note += " " + gatewayProxyMessage
	}
	if tagStage != "paused" {
		if st, ok := s.loadHealth(); !ok {
			note += " 同步状态文件异常，请检查。"
		} else if st.Blocked {
			note += " 授权失效或权限不足，已暂停。更新密钥后请验证连接。"
		} else if time.Now().Before(st.Next) {
			note += " 上次未完成，可在 " + st.Next.UTC().Format("01-02 15:04 UTC") + " 后重试。"
		} else if !st.Last.IsZero() {
			note += fmt.Sprintf(" 上次 %s UTC，更新 %d 条记录、%d 个片段。", st.Last.UTC().Format("01-02 15:04"), st.Records, st.Clips)
			if st.Quarantined > 0 {
				note += fmt.Sprintf(" 已隔离 %d 条超出当前范围的记录，未改写原文档。", st.Quarantined)
			}
			if st.Oversized > 0 {
				note += fmt.Sprintf(" 已隔离 %d 条超出大小限制的记录，未改写原文档，下次同步重试。", st.Oversized)
			}
			if st.Partial {
				note += " 尚有续页。"
			}
		}
	}
	check := tap("gateway_check", "验证官方连接")
	check.Action.Confirm = "仅检查一个全天智记片段的结构，不保存内容。成功会解除授权暂停，已开启的计划将恢复。"
	items := []wire.Component{prose(note), check}
	if s.cfg.Gateway {
		start := tap("gateway_sync", "立即导入官方智记")
		start.Action.Confirm = "读取指定起点后的转写，保存到敏感知识库和本地时间线？"
		items = append(items, start)
	}
	if s.previewOwner(r) {
		if s.previewReady(r) {
			preview := tap("gateway_preview", "预览今日官方原话（只读，不保存）")
			preview.Action.Confirm = "从雷鸟全天智记只读读取今日原文，仅本次显示，不缓存、不写入知识库、时间线或收件箱？"
			items = append(items, preview)
		}
		preflight := tap("gateway_preflight", "检查网络与授权")
		preflight.Action.Confirm = "仅做一次只读网络预检，不保存转写、不修改同步状态。"
		items = append(items, preflight)
	}
	return part("记忆传送门", items...)
}
func (s *importer) gatewayAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if !s.rayneoActive || r.Contribution != "rayneo" || r.Placement != "extension_page" || len(r.Values) > 0 {
		return nil, invalidPage()
	}
	msg, e := s.gatewayRun(ctx, r.Hub, r.Action == "gateway_check", false)
	if e != nil {
		msg = e.Message
	}
	return &wire.ActionResult{Toast: msg}, nil
}
func (s *importer) gatewayScheduled(ctx context.Context, h *ext.Hub, _ wire.ScheduleRunParams) (wire.ScheduleRunResult, error) {
	if s.cfg.Gateway && s.cfg.GatewayPeriodic && s.portal.scheduled {
		if _, e := s.gatewayRun(ctx, h, false, true); e != nil {
			return wire.ScheduleRunResult{}, e
		}
	}
	return wire.ScheduleRunResult{}, nil
}
func gatewayError(code, msg string) *ext.Error { return &ext.Error{Code: code, Message: msg} }
func gatewayFault(err error) *ext.Error {
	return gatewayFaultCode(transport.Code(err))
}
func gatewayFaultCode(code string) *ext.Error {
	switch code {
	case "http_401", "http_403", "tool_scope_denied", "tool_invalid_token", "tool_forbidden", "tool_token_expired", "tool_unauthorized", "tool_error":
		return gatewayError("gateway_auth", "授权不可用或返回未识别的拒绝信息，已暂停。请检查全天智记授权后验证连接。")
	case "tool_invalid_cursor", "tool_cursor_expired", "http_404":
		return gatewayError("gateway_cursor", "续页失效，下次从首页恢复。")
	case "tool_rate_limited", "http_429":
		return gatewayError("gateway_rate", "服务限流，稍后重试。")
	case "tool_too_large", "response_too_large":
		return gatewayError("gateway_size", "有记录超出限制，未截取。")
	case "tool_invalid_params", "invalid_page", "unsupported_protocol":
		return gatewayError("gateway_format", "请检查传送门兼容性。")
	}
	return gatewayError("gateway_unavailable", "连接或来源暂不可用，稍后重试。")
}

type gatewayWindow struct {
	From int64 `json:"start_ms"`
	To   int64 `json:"end_ms"`
}

type gatewayBatch struct {
	quarantined map[string]bool
	oversized   map[string]bool
	window      gatewayWindow
	records     map[string]bool
	clips       map[string]bool
}

func (s *importer) gatewayRun(ctx context.Context, h *ext.Hub, check, auto bool) (string, *ext.Error) {
	g := &s.portal
	if !g.run.TryLock() {
		return "", gatewayError("busy", "官方智记正在同步。")
	}
	defer g.run.Unlock()
	if code, m := s.gatewaySetup(check); code != "" {
		return "", gatewayError(code, m)
	}
	if g.noProxy {
		s.official.clear()
		s.contextClear()
		return "", gatewayError(gatewayProxyMissingCode, gatewayProxyMessage)
	}
	st, ok := s.loadHealth()
	bad := gatewayError("gateway_state", "无法确认同步状态，已停止。")
	if !ok {
		s.official.clear()
		s.contextClear()
		return "", bad
	}
	if !check && (st.Blocked || g.halt) {
		s.official.clear()
		s.contextClear()
		return "", gatewayError("gateway_auth", "官方导入已暂停，请更新密钥并验证连接。")
	}
	if time.Now().Before(st.Next) && !(check && st.Blocked) {
		return "", gatewayError("gateway_wait", "上次同步未完成，请稍后重试。")
	}
	budget := manualSyncBudget
	if auto {
		budget = scheduledSyncBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	batch := gatewayBatch{records: map[string]bool{}, clips: map[string]bool{}, quarantined: map[string]bool{}, oversized: map[string]bool{}}
	g.retryDelay = 0
	var fault *ext.Error
	if check {
		page, err := g.client(ctx, 1, nil)
		if err != nil {
			fault = err
		} else if len(page.Items) > 1 {
			fault = gatewayFormat()
		} else {
			_, fault = decodeGateway(page, 0)
		}
	} else {
		if err := s.beginOfficial(); err != nil {
			return "", err
		}
		fault = s.gatewayPull(ctx, &batch)
		if len(batch.records) > 0 && h != nil && s.timelineActive {
			_ = h.Invalidate("journal")
		}
	}
	now := time.Now().UTC()
	if fault != nil {
		if fault.Code == "gateway_auth" {
			st.Blocked = true
			g.halt = true
			g.cursor = nil
			g.consumed = nil
		}
		st.Failures = min(6, st.Failures+1)
		st.Next = now.Add(max(g.retryDelay, time.Duration(min(120, 5<<(st.Failures-1)))*time.Minute))
	} else {
		st.Failures = 0
		st.Next = time.Time{}
		if check {
			st.Blocked = false
			g.halt = false
			g.cursor = nil
			g.consumed = nil
		} else {
			st.Last = now
			st.Quarantined = len(batch.quarantined)
			st.Oversized = len(batch.oversized)
			st.Records = len(batch.records)
			st.Clips = len(batch.clips)
			st.Partial = g.cursor != nil
		}
	}
	if writePrivate(s.statusPath(), st) != nil {
		s.official.clear()
		s.contextClear()
		g.halt = true
		return "", bad
	}
	if st.Blocked {
		if err := s.resetOfficial(); err != nil {
			return "", err
		}
		if err := s.resetContext(); err != nil {
			return "", err
		}
	} else if check && fault == nil && s.official.epoch == 0 && s.contextEpoch() == 0 {
		if err := s.startOfficial(now); err != nil {
			return "", err
		}
	} else if !check && fault == nil {
		if err := s.refreshOfficial(batch, now); err != nil {
			return "", err
		}
	} else if fault != nil && fault.Code != "gateway_rate" && fault.Code != "gateway_unavailable" {
		s.official.clear()
		s.contextClear()
	}
	if fault != nil {
		return "", fault
	}
	if check {
		return "已验证全天智记读取。未保存转写。", nil
	}
	if s.recordDigestRunAfterSync(ctx, h, batch) && h != nil && s.timelineActive {
		_ = h.Invalidate("journal")
	}
	msg := fmt.Sprintf("已更新 %d 条官方记录、%d 个片段。", len(batch.records), len(batch.clips))
	if st.Quarantined > 0 {
		msg += fmt.Sprintf(" 已隔离 %d 条超出当前范围的记录，未改写原文档。", st.Quarantined)
	}
	if st.Oversized > 0 {
		msg += fmt.Sprintf(" 已隔离 %d 条超出大小限制的记录，未改写原文档，下次同步重试。", st.Oversized)
	}
	if st.Partial {
		msg += " 尚有续页，下一轮继续。"
	}
	return msg, nil
}

// Always check the head and use the bounded page budget even when it
// is unchanged. Late corrections can appear anywhere in a sliding window.
func (s *importer) gatewayPull(ctx context.Context, b *gatewayBatch) (fault *ext.Error) {
	g := &s.portal
	if e := s.expireGateway(time.Now()); e != nil {
		return e
	}
	pending := g.cursor
	if pending == nil {
		g.consumed = make(map[string]bool)
	}
	var cursor *string
	versions := map[string]string{}
	// Preflight this bounded poll before committing an ambiguous overlap.
	// A failed scan must not skip its uncommitted pages on the next run.
	defer func() {
		if fault != nil {
			g.cursor, g.consumed = nil, nil
		}
	}()
	var pages []map[string][]line
	b.window.To = maxMillis
	restarted := false
	for n := 0; n < gatewayPages; n++ {
		if ctx.Err() != nil {
			return gatewayFault(ctx.Err())
		}
		page, err := g.client(ctx, 50, cursor)
		if err != nil {
			e := err
			if e.Code == "gateway_cursor" {
				g.cursor = nil
				g.consumed = nil
				if cursor != nil && !restarted && n+1 < gatewayPages {
					cursor = nil
					pending = nil
					g.consumed = make(map[string]bool)
					restarted = true
					continue
				}
			}
			return e
		}
		// Re-evaluate this page's provider bounds for every write, including
		// a resumed cursor. A prior page may have had a wider window.
		w, ok := gatewayBounds(page.Window)
		if !ok {
			return gatewayFormat()
		}
		b.window.From = max(b.window.From, w.From)
		b.window.To = min(b.window.To, w.To)
		if b.window.To <= b.window.From {
			return gatewayFormat()
		}
		groups, e := decodeGatewayItems(page, g.since, w)
		if e != nil {
			return e
		}
		// Without a revision, two different values in one poll are
		// ambiguous. Do not blacklist the first as a historical value.
		for id, rows := range groups {
			if b.quarantined[id] || b.oversized[id] {
				continue
			}
			for _, x := range rows {
				digest := gatewayDigest(x)
				if prev, ok := versions[x.Key]; ok && prev != digest {
					g.cursor, g.consumed = nil, nil
					return gatewayError("gateway_conflict", "同一轮返回了冲突的片段版本，已停止，请稍后复核。")
				}
				versions[x.Key] = digest
			}
		}
		pages = append(pages, groups)
		if cursor != nil {
			g.consumed[hashID(*cursor)] = true
		}
		next := page.NextCursor
		if pending != nil && next != nil {
			next, pending = pending, nil
		}
		if next == nil {
			g.cursor, g.consumed = nil, nil
			break
		}
		if *next == "" || g.consumed[hashID(*next)] || len(g.consumed) >= 4096 {
			g.cursor, g.consumed = nil, nil
			return gatewayError("gateway_cursor", "续页重复或超出扫描上限，已停止本轮。")
		}
		g.cursor = next
		cursor = next
	}
	// Examine all fragments of a record before its first write. When
	// updating a saved document, fold later corrections into the first
	// merge. Replaying a pending snapshot on an earlier sibling page
	// must never briefly resend text corrected on a subsequent page.
	first := make(map[string]int)
	for i, groups := range pages {
		for id, rows := range groups {
			for _, x := range rows {
				if x.At < max(g.since, b.window.From) || x.End > b.window.To {
					b.quarantined[id] = true
					break
				}
			}
			j, seen := first[id]
			if !seen {
				first[id] = i
				continue
			}
			base := filepath.Join(s.gatewayBase(), id)
			_, pendingErr := os.Lstat(base + ".pending")
			_, savedErr := os.Lstat(base + ".json")
			if !errors.Is(pendingErr, os.ErrNotExist) || !errors.Is(savedErr, os.ErrNotExist) {
				pages[j][id] = append(pages[j][id], rows...)
				delete(groups, id)
			}
		}
	}
	for _, groups := range pages {
		for _, rows := range groups {
			if ctx.Err() != nil {
				return gatewayFault(ctx.Err())
			}
			if _, e := s.mergeGateway(ctx, rows, *b); e != nil {
				return e
			}
		}
	}
	if g.cursor == nil {
		return s.retryGateway(ctx, *b)
	}
	return nil
}
func gatewayFormat() *ext.Error {
	return gatewayError("gateway_format", "官方记录结构或时间窗口异常，未跳过本页。")
}
func gatewayBounds(raw json.RawMessage) (gatewayWindow, bool) {
	var w gatewayWindow
	if json.Unmarshal(raw, &w) != nil || w.From < 1e12 || w.To <= w.From || w.To > maxMillis {
		return gatewayWindow{}, false
	}
	return w, true
}
func decodeGateway(p transport.Page, since int64) (map[string][]line, *ext.Error) {
	w, ok := gatewayBounds(p.Window)
	if !ok {
		return nil, gatewayFormat()
	}
	return decodeGatewayItems(p, since, w)
}
func decodeGatewayItems(p transport.Page, since int64, w gatewayWindow) (map[string][]line, *ext.Error) {
	if p.Items == nil || len(p.Items) > 50 {
		return nil, gatewayFormat()
	}
	groups := map[string][]line{}
	for _, raw := range p.Items {
		var x struct {
			Kind    string `json:"type"`
			Record  string `json:"record_id"`
			Clip    string `json:"clip_id"`
			Start   int64  `json:"start_ms"`
			End     int64  `json:"end_ms"`
			Content string `json:"content"`
		}
		if json.Unmarshal(raw, &x) != nil || x.Kind != "" && x.Kind != "lifelog" || x.Start < 1e12 || x.End < x.Start || x.End > maxMillis || x.End < w.From || x.Start > w.To {
			return nil, gatewayFormat()
		}
		if x.Start < since || x.Start < w.From {
			continue
		}
		if strings.TrimSpace(x.Record) == "" || strings.TrimSpace(x.Clip) == "" || len(x.Record) > 1024 || len(x.Clip) > 1024 || !validGatewayText(x.Content) {
			return nil, gatewayFormat()
		}
		id := hashID("rayneo/lifelog/v1/" + x.Record)
		l := line{Key: hashID(id + "/" + x.Clip), Session: id, At: x.Start, End: x.End, Text: x.Content, Speaker: "unknown"}
		groups[id] = append(groups[id], l)
	}
	return groups, nil
}
