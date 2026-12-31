package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	defaultMentionPollInterval      = 2 * time.Second
	defaultInviteSettleDelay        = 600 * time.Millisecond
	maxProcessedMsgIDs              = 2000
	maxMentionRetryAttempts         = 5
	maxImagesPerTrigger             = 4
	maxImageBytes                   = 10 * 1024 * 1024
	attachmentRetention             = 7 * 24 * time.Hour
	attachmentsSectionHeader        = "### 附带群聊截图（可直接 read_file 查看）"
	routingPreferencesSectionHeader = "### 本地策略倾向（仅供参考，严禁越权）"
	maxPolicyChatIDs                = 200
	maxPolicyKeywords               = 200
	maxPolicyNoteRunes              = 160
	maxPolicyItemRunes              = 120
	maxRoutingPreferencesRunes      = 1000
)

var (
	markdownImageRe   = regexp.MustCompile(`!\[[^\]]*\]\((img_[A-Za-z0-9_-]+)\)`)
	bracketImageRe    = regexp.MustCompile(`(?i)\[(?:image|图片)\s*[:：]\s*(img_[A-Za-z0-9_-]+)\]`)
	rawImageKeyRe     = regexp.MustCompile(`img_[A-Za-z0-9_-]+`)
	strictImgKeyRe    = regexp.MustCompile(`^img_[A-Za-z0-9_-]+$`)
	strictOmMsgIDRe   = regexp.MustCompile(`^om_[A-Za-z0-9_-]+$`)
	nonSafeSegRe      = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
	personaTagRe      = regexp.MustCompile(`(?i)</?persona-[^>\n]*>?`)
	systemPromptTagRe = regexp.MustCompile(`(?i)</?(?:system|oncall_meta|instructions|assistant_prompt)[^>\n]*>?`)
	barePersonaTagRe  = regexp.MustCompile(`(?i)<persona-`)
)

type feishuImageRef struct {
	MessageID string
	FileKey   string
}

// --- Blacklist & Filter Policy (Hot-Reloadable JSON + Safe Defaults) ---

type mentionRouterPolicy struct {
	Version             int               `json:"version"`
	Description         string            `json:"description,omitempty"`
	BlockedChatIDs      []string          `json:"blocked_chat_ids"`
	BlockedChatNotes    map[string]string `json:"blocked_chat_notes,omitempty"`
	AllowedChatIDs      []string          `json:"allowed_chat_ids,omitempty"`
	AllowedChatNotes    map[string]string `json:"allowed_chat_notes,omitempty"`
	BlockedChatKeywords []string          `json:"blocked_chat_keywords"`
	IgnoreSenderIDs     []string          `json:"ignore_sender_ids"`
	IgnoreSenderNames   []string          `json:"ignore_sender_names"`
	IgnoreTextMarkers   []string          `json:"ignore_text_markers"`
	RoutingPreferences  string            `json:"routing_preferences,omitempty"`
}

type compiledMentionPolicy struct {
	raw                mentionRouterPolicy
	blockedIDSet       map[string]bool
	allowedIDSet       map[string]bool
	blockedKeywords    []string
	ignoreSenderIDSet  map[string]bool
	ignoreSenderNames  []string
	ignoreTextMarkers  []string
	routingPreferences string
}

func sanitizeRoutingPreferences(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = stripControls(s)
	s = personaTagRe.ReplaceAllString(s, "")
	s = systemPromptTagRe.ReplaceAllString(s, "")
	s = barePersonaTagRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	return truncRunesRaw(s, maxRoutingPreferencesRunes)
}

func formatRoutingPreferencesSection(prefs string) string {
	clean := sanitizeRoutingPreferences(prefs)
	if clean == "" {
		return ""
	}
	return "\n" + routingPreferencesSectionHeader + "\n" + clean + "\n"
}

func sanitizePolicyChatID(raw string) (string, error) {
	s := strings.TrimSpace(stripControls(raw))
	if s == "" {
		return "", fmt.Errorf("chat_id 不能为空")
	}
	if strings.ContainsAny(s, " \t\r\n") {
		return "", fmt.Errorf("chat_id 不能包含空白字符: %q", s)
	}
	if len([]rune(s)) > maxPolicyItemRunes {
		return "", fmt.Errorf("chat_id 超过最大长度限制（%d）", maxPolicyItemRunes)
	}
	return s, nil
}

func sanitizePolicyItem(raw string, maxRunes int) string {
	s := strings.TrimSpace(stripControls(raw))
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return truncRunesRaw(s, maxRunes)
}

func parsePolicyListText(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, p := range parts {
		item := sanitizePolicyItem(p, maxPolicyItemRunes)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
		if len(out) >= maxPolicyKeywords {
			break
		}
	}
	return out
}

func dedupePolicyStrings(items []string, limit, maxRunes int, disallowSpace bool) []string {
	out := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, raw := range items {
		item := sanitizePolicyItem(raw, maxRunes)
		if item == "" || (disallowSpace && strings.ContainsAny(item, " \t\r\n")) {
			continue
		}
		if seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func sanitizePolicyNotes(notes map[string]string) map[string]string {
	if len(notes) == 0 {
		return nil
	}
	out := make(map[string]string, len(notes))
	for k, v := range notes {
		id, err := sanitizePolicyChatID(k)
		if err != nil {
			continue
		}
		note := sanitizePolicyItem(v, maxPolicyNoteRunes)
		if note == "" {
			continue
		}
		out[id] = note
		if len(out) >= maxPolicyChatIDs*2 {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeMentionPolicy(p mentionRouterPolicy) mentionRouterPolicy {
	if p.Version <= 0 {
		p.Version = 1
	}
	p.Description = sanitizePolicyItem(p.Description, 300)
	p.BlockedChatIDs = dedupePolicyStrings(p.BlockedChatIDs, maxPolicyChatIDs, maxPolicyItemRunes, true)
	p.BlockedChatNotes = sanitizePolicyNotes(p.BlockedChatNotes)
	p.AllowedChatIDs = dedupePolicyStrings(p.AllowedChatIDs, maxPolicyChatIDs, maxPolicyItemRunes, true)
	p.AllowedChatNotes = sanitizePolicyNotes(p.AllowedChatNotes)
	p.BlockedChatKeywords = dedupePolicyStrings(p.BlockedChatKeywords, maxPolicyKeywords, maxPolicyItemRunes, false)
	p.IgnoreSenderIDs = dedupePolicyStrings(p.IgnoreSenderIDs, maxPolicyKeywords, maxPolicyItemRunes, true)
	p.IgnoreSenderNames = dedupePolicyStrings(p.IgnoreSenderNames, maxPolicyKeywords, maxPolicyItemRunes, false)
	p.IgnoreTextMarkers = dedupePolicyStrings(p.IgnoreTextMarkers, maxPolicyKeywords, maxPolicyItemRunes, false)
	p.RoutingPreferences = sanitizeRoutingPreferences(p.RoutingPreferences)
	return p
}

func cloneMentionPolicy(p mentionRouterPolicy) mentionRouterPolicy {
	out := mentionRouterPolicy{
		Version:             p.Version,
		Description:         p.Description,
		BlockedChatIDs:      append([]string{}, p.BlockedChatIDs...),
		AllowedChatIDs:      append([]string{}, p.AllowedChatIDs...),
		BlockedChatKeywords: append([]string{}, p.BlockedChatKeywords...),
		IgnoreSenderIDs:     append([]string{}, p.IgnoreSenderIDs...),
		IgnoreSenderNames:   append([]string{}, p.IgnoreSenderNames...),
		IgnoreTextMarkers:   append([]string{}, p.IgnoreTextMarkers...),
		RoutingPreferences:  p.RoutingPreferences,
	}
	if len(p.BlockedChatNotes) > 0 {
		out.BlockedChatNotes = make(map[string]string, len(p.BlockedChatNotes))
		for k, v := range p.BlockedChatNotes {
			out.BlockedChatNotes[k] = v
		}
	}
	if len(p.AllowedChatNotes) > 0 {
		out.AllowedChatNotes = make(map[string]string, len(p.AllowedChatNotes))
		for k, v := range p.AllowedChatNotes {
			out.AllowedChatNotes[k] = v
		}
	}
	return out
}

func defaultMentionPolicy() mentionRouterPolicy {
	return mentionRouterPolicy{
		Version:        1,
		BlockedChatIDs: []string{},
		AllowedChatIDs: []string{},
		BlockedChatKeywords: []string{
			"周会", "例会", "team align", "分享讨论会",
			"全员", "大家庭", "保密", "机密", "老板", "行政", "闲聊",
			"二手", "数码交易", "餐饮", "美食", "外卖", "拼饭",
			"生活话题", "健身房", "租房", "买房", "表情包", "斗图",
			"拼车", "顺风车", "团购", "福利", "摸鱼",
			"羽毛球", "篮球", "足球", "钓鱼", "宠物", "旅游", "相亲", "吐槽",
		},
		IgnoreSenderIDs: []string{"1"},
		IgnoreSenderNames: []string{
			"系统消息", "小助手",
			"诊断助手", "监控通知", "feishu-oncall-agent",
		},
		IgnoreTextMarkers: []string{
			"【AI 代发", "🤖 AI 代答", "🤖 消息归档", "[feishu-oncall-agent]",
			"不用查", "已解决", "搞定了", "先忽略", "没事了", "算了",
		},
	}
}

func compileMentionPolicy(p mentionRouterPolicy) *compiledMentionPolicy {
	p = normalizeMentionPolicy(p)
	cp := &compiledMentionPolicy{
		raw:                p,
		blockedIDSet:       make(map[string]bool, len(p.BlockedChatIDs)),
		allowedIDSet:       make(map[string]bool, len(p.AllowedChatIDs)),
		blockedKeywords:    make([]string, 0, len(p.BlockedChatKeywords)),
		ignoreSenderIDSet:  make(map[string]bool, len(p.IgnoreSenderIDs)),
		ignoreSenderNames:  make([]string, 0, len(p.IgnoreSenderNames)),
		ignoreTextMarkers:  make([]string, 0, len(p.IgnoreTextMarkers)),
		routingPreferences: p.RoutingPreferences,
	}
	for _, id := range p.BlockedChatIDs {
		if s := strings.TrimSpace(id); s != "" {
			cp.blockedIDSet[s] = true
		}
	}
	for _, id := range p.AllowedChatIDs {
		if s := strings.TrimSpace(id); s != "" {
			cp.allowedIDSet[s] = true
		}
	}
	for _, kw := range p.BlockedChatKeywords {
		if s := strings.ToLower(strings.TrimSpace(kw)); s != "" {
			cp.blockedKeywords = append(cp.blockedKeywords, s)
		}
	}
	for _, id := range p.IgnoreSenderIDs {
		if s := strings.TrimSpace(id); s != "" {
			cp.ignoreSenderIDSet[s] = true
		}
	}
	for _, name := range p.IgnoreSenderNames {
		if s := strings.ToLower(strings.TrimSpace(name)); s != "" {
			cp.ignoreSenderNames = append(cp.ignoreSenderNames, s)
		}
	}
	for _, marker := range p.IgnoreTextMarkers {
		if s := strings.ToLower(strings.TrimSpace(marker)); s != "" {
			cp.ignoreTextMarkers = append(cp.ignoreTextMarkers, s)
		}
	}
	return cp
}

func (cp *compiledMentionPolicy) CheckChatBlocked(numericChatID, openChatID string, chatNames ...string) (bool, string) {
	if cp == nil {
		return false, ""
	}
	if id := strings.TrimSpace(numericChatID); id != "" && cp.blockedIDSet[id] {
		return true, "blocked_chat_id:" + id
	}
	if id := strings.TrimSpace(openChatID); id != "" && cp.blockedIDSet[id] {
		return true, "blocked_chat_id:" + id
	}
	for _, rawName := range chatNames {
		name := strings.TrimSpace(rawName)
		if name == "" {
			continue
		}
		lower := strings.ToLower(name)
		collapsed := strings.Join(strings.Fields(lower), " ")
		for _, kw := range cp.blockedKeywords {
			if strings.Contains(lower, kw) || strings.Contains(collapsed, kw) {
				return true, "blocked_chat_keyword:" + kw
			}
		}
	}
	return false, ""
}

func (cp *compiledMentionPolicy) HasAllowedChatFilter() bool {
	return cp != nil && len(cp.allowedIDSet) > 0
}

func (cp *compiledMentionPolicy) CheckChatAllowed(numericChatID, openChatID string) (bool, string) {
	if cp == nil || len(cp.allowedIDSet) == 0 {
		return true, ""
	}
	if id := strings.TrimSpace(numericChatID); id != "" && cp.allowedIDSet[id] {
		return true, ""
	}
	if id := strings.TrimSpace(openChatID); id != "" && cp.allowedIDSet[id] {
		return true, ""
	}
	return false, "not_in_allowed_chat_ids"
}

func (cp *compiledMentionPolicy) RoutingPreferences() string {
	if cp == nil {
		return ""
	}
	return cp.routingPreferences
}

func (cp *compiledMentionPolicy) EffectiveBlockedCount() int {
	if cp == nil {
		return 0
	}
	return len(cp.blockedIDSet)
}

func (cp *compiledMentionPolicy) EffectiveAllowedCount() int {
	if cp == nil {
		return 0
	}
	return len(cp.allowedIDSet)
}

func (cp *compiledMentionPolicy) CheckSenderIgnored(senderID, senderName string) (bool, string) {
	if cp == nil {
		return false, ""
	}
	if id := strings.TrimSpace(senderID); id != "" && cp.ignoreSenderIDSet[id] {
		return true, "ignore_sender_id:" + id
	}
	lowerName := strings.ToLower(strings.TrimSpace(senderName))
	if lowerName != "" {
		for _, bad := range cp.ignoreSenderNames {
			if lowerName == bad || strings.Contains(lowerName, bad) {
				return true, "ignore_sender_name:" + bad
			}
		}
	}
	return false, ""
}

func (cp *compiledMentionPolicy) CheckTextIgnored(text string) (bool, string) {
	if cp == nil {
		return false, ""
	}
	lower := strings.ToLower(text)
	if strings.TrimSpace(lower) == "" {
		return false, ""
	}
	for _, marker := range cp.ignoreTextMarkers {
		if strings.Contains(lower, marker) {
			return true, "ignore_text_marker:" + marker
		}
	}
	return false, ""
}

type mentionPolicyLoader struct {
	path string

	mu              sync.Mutex
	extraBlockedIDs map[string]bool
	extraAllowedIDs map[string]bool
	file            os.FileInfo
	loaded          bool
	cached          *compiledMentionPolicy
}

func newMentionPolicyLoader(path string) *mentionPolicyLoader {
	return &mentionPolicyLoader{
		path:   expandHomePath(path),
		cached: compileMentionPolicy(defaultMentionPolicy()),
	}
}

func (l *mentionPolicyLoader) SetExtraBlockedIDs(ids map[string]bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.extraBlockedIDs = map[string]bool{}
	for k, v := range ids {
		if v && strings.TrimSpace(k) != "" {
			l.extraBlockedIDs[strings.TrimSpace(k)] = true
		}
	}
	l.recompileWithExtrasLocked()
}

func (l *mentionPolicyLoader) SetExtraAllowedIDs(ids map[string]bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.extraAllowedIDs = map[string]bool{}
	for k, v := range ids {
		if v && strings.TrimSpace(k) != "" {
			l.extraAllowedIDs[strings.TrimSpace(k)] = true
		}
	}
	l.recompileWithExtrasLocked()
}

func (l *mentionPolicyLoader) recompileWithExtrasLocked() {
	if l.cached == nil {
		l.cached = compileMentionPolicy(defaultMentionPolicy())
	} else {
		l.cached = compileMentionPolicy(l.cached.raw)
	}
	l.mergeExtrasLocked(l.cached)
}

func (l *mentionPolicyLoader) mergeExtrasLocked(cp *compiledMentionPolicy) {
	if cp == nil {
		return
	}
	for id := range l.extraBlockedIDs {
		cp.blockedIDSet[id] = true
	}
	for id := range l.extraAllowedIDs {
		cp.allowedIDSet[id] = true
	}
}

func (l *mentionPolicyLoader) Load() *compiledMentionPolicy {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.loadLocked()
}

// ValidateInitial distinguishes an unconfigured first run from a broken policy.
func (l *mentionPolicyLoader) ValidateInitial(previous *mentionPolicyLoader) error {
	var required bool
	if previous != nil && previous.path == l.path {
		previous.mu.Lock()
		required = previous.loaded
		previous.mu.Unlock()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.refreshLocked(); err != nil {
		return err
	}
	if required && !l.loaded {
		return errors.New("restore the previous mention policy before restarting")
	}
	return nil
}

func (l *mentionPolicyLoader) loadLocked() *compiledMentionPolicy {
	// A failed refresh must never revoke the last valid restrictions.
	_ = l.refreshLocked()
	return l.cached
}

func (l *mentionPolicyLoader) refreshLocked() error {
	if l.path == "" {
		return nil
	}
	info, err := os.Lstat(l.path)
	if !l.loaded && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return errors.New("check that the mention policy is a readable regular file under 1 MiB")
	}
	if l.loaded && l.file != nil && info.ModTime().Equal(l.file.ModTime()) && info.Size() == l.file.Size() && os.SameFile(info, l.file) {
		return nil
	}
	raw, err := os.ReadFile(l.path)
	if err != nil {
		return errors.New("cannot read the mention policy")
	}
	var p *mentionRouterPolicy
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&p) != nil || p == nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid mention policy JSON")
	}
	for _, ids := range [][]string{p.AllowedChatIDs, p.BlockedChatIDs} {
		if len(ids) > maxPolicyChatIDs {
			return errors.New("too many chat IDs in the mention policy")
		}
		for _, id := range ids {
			if _, err := sanitizePolicyChatID(id); err != nil {
				return errors.New("invalid chat ID in the mention policy")
			}
		}
	}
	cp := compileMentionPolicy(*p)
	l.mergeExtrasLocked(cp)
	l.cached = cp
	l.file = info
	l.loaded = true
	return nil
}

func (l *mentionPolicyLoader) RawPolicy() mentionRouterPolicy {
	l.mu.Lock()
	defer l.mu.Unlock()
	cp := l.loadLocked()
	return cloneMentionPolicy(cp.raw)
}

func (l *mentionPolicyLoader) Save(p mentionRouterPolicy) (*compiledMentionPolicy, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.saveLocked(p)
}

func (l *mentionPolicyLoader) Update(fn func(*mentionRouterPolicy) error) (*compiledMentionPolicy, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.refreshLocked(); err != nil {
		return nil, err
	}
	next := cloneMentionPolicy(l.cached.raw)
	if err := fn(&next); err != nil {
		return nil, err
	}
	return l.saveLocked(next)
}

func (l *mentionPolicyLoader) saveLocked(p mentionRouterPolicy) (*compiledMentionPolicy, error) {
	if strings.TrimSpace(l.path) == "" {
		return nil, fmt.Errorf("未配置策略文件路径")
	}
	perm := os.FileMode(0o600)
	if st, err := os.Lstat(l.path); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("拒绝写入符号链接策略文件")
		}
		if st.IsDir() {
			return nil, fmt.Errorf("策略路径指向目录而非文件")
		}
		if pMode := st.Mode().Perm(); pMode != 0 {
			perm = pMode
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("检查策略文件状态失败: %w", err)
	}

	norm := normalizeMentionPolicy(p)
	raw, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("序列化策略失败: %w", err)
	}
	raw = append(raw, '\n')

	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建策略目录失败: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".mention-router-policy.*.tmp")
	if err != nil {
		return nil, fmt.Errorf("创建临时策略文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("设置临时策略文件权限失败: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("写入临时策略文件失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("落盘临时策略文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("关闭临时策略文件失败: %w", err)
	}
	if err := os.Rename(tmpPath, l.path); err != nil {
		return nil, fmt.Errorf("原子替换策略文件失败: %w", err)
	}
	cleanup = false

	cp := compileMentionPolicy(norm)
	l.mergeExtrasLocked(cp)
	l.cached = cp
	l.file, _ = os.Lstat(l.path)
	l.loaded = true
	return cp, nil
}

// --- Archive Read-Only SQLite Reader (Zero CGO, mode=ro via python3) ---

type archiveMessage struct {
	RowID       int64  `json:"id"`
	MsgID       string `json:"msg_id"`
	ChatID      string `json:"chat_id"`
	ChatName    string `json:"chat_name"`
	ChatType    int    `json:"chat_type"`
	SenderID    string `json:"sender_id"`
	SenderName  string `json:"sender_name"`
	MsgType     int    `json:"msg_type"`
	MsgTypeName string `json:"msg_type_name"`
	Content     string `json:"content"`
	ContentData string `json:"content_data"`
	CreateTime  int64  `json:"create_time"`
	RootID      string `json:"root_id"`
	ParentID    string `json:"parent_id"`
	Anchor      string `json:"anchor"`
}

type archiveDBReader interface {
	MaxRowID(ctx context.Context, dbPath string) (int64, error)
	FetchMessagesAfter(ctx context.Context, dbPath string, afterRowID int64, limit int) ([]archiveMessage, error)
	HasSubsequentReply(ctx context.Context, dbPath, chatID string, afterRowID int64, ownerNumericID string, botNames []string) (bool, string, error)
}

type sqlitePyReader struct {
	pythonBin string
}

func newSQLitePyReader() *sqlitePyReader {
	py := "/usr/bin/python3"
	if _, err := os.Stat(py); err != nil {
		if found, err2 := exec.LookPath("python3"); err2 == nil {
			py = found
		}
	}
	return &sqlitePyReader{pythonBin: py}
}

const pyArchiveQueryScript = `
import json, sqlite3, sys
from urllib.parse import quote

op = sys.argv[1]
db_path = sys.argv[2]
uri = "file:" + quote(db_path, safe="/") + "?mode=ro"
conn = sqlite3.connect(uri, uri=True, timeout=2.0)
# Bound each SQLite row before Python materializes any text or blob.
# Connection.setlimit exists on Python 3.11+; bounded() below also caps
# selected values for older interpreters.
if hasattr(conn, "setlimit"):
    conn.setlimit(sqlite3.SQLITE_LIMIT_LENGTH, 256 * 1024)
cur = conn.cursor()

def bounded(expr):
    return "CASE WHEN typeof(" + expr + ")= 'blob' THEN X'00' ELSE substr(" + expr + ",1,65537) END"

def bounded_cols(cols):
    return ", ".join(bounded(c) for c in cols)

def checked(rows):
    for row in rows:
        for value in row:
            if isinstance(value, bytes) or (isinstance(value, str) and len(value.encode("utf-8")) > 65536):
                raise ValueError("archive field too large or not text")
        yield row

if op == "max_id":
    row = cur.execute("SELECT COALESCE(MAX(id), 0) FROM messages").fetchone()
    print(json.dumps({"max_id": int(row[0] if row and row[0] is not None else 0)}))
elif op == "after":
    after_id = int(sys.argv[3])
    limit = min(100, max(1, int(sys.argv[4])))
    cols = [
        "COALESCE(m.id,0)", "COALESCE(m.msg_id,'')", "COALESCE(m.chat_id,'')",
        "COALESCE(NULLIF(m.chat_name,''), c.name, '')",
        "COALESCE(m.chat_type, c.chat_type, 0)",
        "COALESCE(m.sender_id,'')", "COALESCE(m.sender_name,'')",
        "COALESCE(m.msg_type, 0)", "COALESCE(m.msg_type_name,'')",
        "COALESCE(m.content,'')", "COALESCE(m.content_data,'')",
        "COALESCE(m.create_time, 0)",
        "COALESCE(m.root_id,'')", "COALESCE(m.parent_id,'')", "COALESCE(m.anchor,'')",
    ]
    sql = (
        "SELECT " + bounded_cols(cols) + " FROM messages m "
        "LEFT JOIN chats c ON c.chat_id = m.chat_id "
        "WHERE m.id > ? AND m.recalled_at IS NULL "
        "ORDER BY m.id ASC LIMIT ?"
    )
    rows = checked(cur.execute(sql, (after_id, limit)))
    out = []
    for r in rows:
        out.append({
            "id": int(r[0]), "msg_id": str(r[1]), "chat_id": str(r[2]),
            "chat_name": str(r[3]), "chat_type": int(r[4]),
            "sender_id": str(r[5]), "sender_name": str(r[6]),
            "msg_type": int(r[7]), "msg_type_name": str(r[8]),
            "content": str(r[9]), "content_data": str(r[10]),
            "create_time": int(r[11]),
            "root_id": str(r[12]), "parent_id": str(r[13]), "anchor": str(r[14]),
        })
    print(json.dumps(out, ensure_ascii=False))
elif op == "subsequent":
    chat_id = sys.argv[3]
    after_id = int(sys.argv[4])
    owner_id = sys.argv[5]
    bot_names = [x.lower() for x in json.loads(sys.argv[6]) if x]
    cols = ["COALESCE(sender_id,'')", "COALESCE(sender_name,'')", "COALESCE(msg_type,0)"]
    rows = checked(cur.execute(
        "SELECT " + bounded_cols(cols) + " "
        "FROM messages WHERE chat_id = ? AND id > ? AND recalled_at IS NULL ORDER BY id ASC LIMIT 50",
        (chat_id, after_id),
    ))
    replied = False
    who = ""
    for sid, sname, mtype in rows:
        if int(mtype) == 6:
            continue
        if owner_id and str(sid) == owner_id:
            replied = True
            who = "owner:" + str(sname or sid)
            break
        low = str(sname or "").lower()
        for bn in bot_names:
            if bn and bn in low:
                replied = True
                who = "bot:" + str(sname)
                break
        if replied:
            break
    print(json.dumps({"replied": replied, "who": who}, ensure_ascii=False))
conn.close()
`

const maxArchiveOutputBytes = 16 << 20

type archiveOutput struct{ buf bytes.Buffer }

func (out *archiveOutput) Write(p []byte) (int, error) {
	if out.buf.Len()+len(p) > maxArchiveOutputBytes {
		return 0, errors.New("archive output exceeds 16 MiB")
	}
	return out.buf.Write(p)
}

func (r *sqlitePyReader) runQuery(ctx context.Context, args ...string) ([]byte, error) {
	qctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmdArgs := append([]string{"-I", "-c", pyArchiveQueryScript}, args...)
	cmd := exec.CommandContext(qctx, r.pythonBin, cmdArgs...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	var stdout archiveOutput
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, errors.New("cannot read archive safely; check Python 3, file permissions and size limits")
	}
	return bytes.TrimSpace(stdout.buf.Bytes()), nil
}

func (r *sqlitePyReader) MaxRowID(ctx context.Context, dbPath string) (int64, error) {
	out, err := r.runQuery(ctx, "max_id", dbPath)
	if err != nil {
		return 0, err
	}
	var res struct {
		MaxID int64 `json:"max_id"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return 0, err
	}
	return res.MaxID, nil
}

func (r *sqlitePyReader) FetchMessagesAfter(ctx context.Context, dbPath string, afterRowID int64, limit int) ([]archiveMessage, error) {
	if limit <= 0 {
		limit = 100
	}
	out, err := r.runQuery(ctx, "after", dbPath, strconv.FormatInt(afterRowID, 10), strconv.Itoa(limit))
	if err != nil {
		return nil, err
	}
	var msgs []archiveMessage
	if err := json.Unmarshal(out, &msgs); err != nil {
		return nil, err
	}
	return msgs, nil
}

func (r *sqlitePyReader) HasSubsequentReply(ctx context.Context, dbPath, chatID string, afterRowID int64, ownerNumericID string, botNames []string) (bool, string, error) {
	rawBots, _ := json.Marshal(botNames)
	out, err := r.runQuery(ctx, "subsequent", dbPath, chatID, strconv.FormatInt(afterRowID, 10), ownerNumericID, string(rawBots))
	if err != nil {
		return false, "", err
	}
	var res struct {
		Replied bool   `json:"replied"`
		Who     string `json:"who"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return false, "", err
	}
	return res.Replied, res.Who, nil
}

// --- Feishu lark-cli Bridge (User Identity, Read + Safe Invite) ---

type feishuChatInfo struct {
	ChatID      string
	Name        string
	ZhName      string
	EnName      string
	External    bool
	MemberCount int
}

type feishuChatBot struct {
	AppID    string `json:"app_id"`
	MemberID string `json:"member_id"`
	ID       string `json:"id"`
	Name     string `json:"name"`
}

type feishuMention struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
}

type feishuSender struct {
	ID         string            `json:"id"`
	IDType     string            `json:"id_type"`
	Name       string            `json:"name"`
	SenderType string            `json:"sender_type"`
	OpenBotID  string            `json:"open_bot_id"`
	I18nNames  map[string]string `json:"sender_i18n_names"`
}

// flexibleInt64 parses JSON integers encoded as numbers, strings (e.g. "26"), empty strings, or null.
type flexibleInt64 int64

func (f *flexibleInt64) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if strings.HasPrefix(s, "\"") && strings.HasSuffix(s, "\"") {
		var str string
		if err := json.Unmarshal(data, &str); err != nil {
			return err
		}
		str = strings.TrimSpace(str)
		if str == "" {
			*f = 0
			return nil
		}
		n, err := strconv.ParseInt(str, 10, 64)
		if err != nil {
			*f = 0
			return nil
		}
		*f = flexibleInt64(n)
		return nil
	}
	var n int64
	if err := json.Unmarshal(data, &n); err == nil {
		*f = flexibleInt64(n)
		return nil
	}
	var fl float64
	if err := json.Unmarshal(data, &fl); err == nil {
		*f = flexibleInt64(int64(fl))
		return nil
	}
	*f = 0
	return nil
}

type feishuChatMessage struct {
	ChatID          string              `json:"chat_id"`
	MessageID       string              `json:"message_id"`
	MessagePosition flexibleInt64       `json:"message_position,omitempty"`
	ThreadID        string              `json:"thread_id"`
	Content         string              `json:"content"`
	CreateTime      string              `json:"create_time"`
	Deleted         bool                `json:"deleted"`
	MsgType         string              `json:"msg_type"`
	Sender          feishuSender        `json:"sender"`
	Mentions        []feishuMention     `json:"mentions"`
	ThreadReplies   []feishuChatMessage `json:"thread_replies"`
}

type groupChatInspection struct {
	ChatID           string
	ChatName         string
	ZhName           string
	EnName           string
	IsExternal       bool
	MemberCount      int
	BotAlreadyInChat bool
}

type feishuBridge interface {
	verifiedOwner(context.Context, string) bool
	GetChatInfo(ctx context.Context, chatID string) (*feishuChatInfo, error)
	ListChatBots(ctx context.Context, chatID string) ([]feishuChatBot, error)
	ListChatMessages(ctx context.Context, chatID string, pageSize int) ([]feishuChatMessage, error)
	InviteBotToChat(ctx context.Context, chatID, botAppID string) (bool, []string, error)
	DownloadMessageImage(ctx context.Context, messageID, fileKey, destDir string) (string, error)
}

type cliFeishuBridge struct{}

func newCLIFeishuBridge() *cliFeishuBridge { return &cliFeishuBridge{} }

func runLarkCLIJSON(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	return runLarkRequest(ctx, timeout, args, nil, nil)
}

func (b *cliFeishuBridge) GetChatInfo(ctx context.Context, chatID string) (*feishuChatInfo, error) {
	raw, err := runLarkCLIJSON(ctx, 20*time.Second,
		"im", "chats", "get", "--as", "user",
		"--chat-id", chatID,
		"--format", "json",
	)
	if err != nil {
		return nil, err
	}
	return parseChatInfo(raw, chatID)
}

func parseChatInfo(raw []byte, chatID string) (*feishuChatInfo, error) {
	var resp struct {
		Data struct {
			ChatID    string            `json:"chat_id"`
			Name      string            `json:"name"`
			External  *bool             `json:"external"`
			UserCount json.Number       `json:"user_count"`
			I18nNames map[string]string `json:"i18n_names"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &resp) != nil || resp.Data.External == nil {
		return nil, errors.New("cannot verify group visibility")
	}
	n, err := strconv.Atoi(resp.Data.UserCount.String())
	if err != nil || n <= 0 {
		return nil, errors.New("cannot verify group size")
	}
	info := &feishuChatInfo{
		ChatID:      resp.Data.ChatID,
		Name:        strings.TrimSpace(resp.Data.Name),
		ZhName:      strings.TrimSpace(resp.Data.I18nNames["zh_cn"]),
		EnName:      strings.TrimSpace(resp.Data.I18nNames["en_us"]),
		External:    *resp.Data.External,
		MemberCount: n,
	}
	if !info.validFor(chatID) {
		return nil, errors.New("cannot verify group identity")
	}
	return info, nil
}

func (info *feishuChatInfo) validFor(chatID string) bool {
	return info != nil && validFeishuOpenChatIDRe.MatchString(chatID) && info.ChatID == chatID && strings.TrimSpace(info.Name) != "" && info.MemberCount > 0
}

func (b *cliFeishuBridge) ListChatBots(ctx context.Context, chatID string) ([]feishuChatBot, error) {
	raw, err := runLarkCLIJSON(ctx, 20*time.Second,
		"im", "+chat-members-list", "--as", "user",
		"--chat-id", chatID,
		"--member-types", "bot",
		"--format", "json",
	)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Data struct {
			Bots      []feishuChatBot `json:"bots"`
			HasMore   bool            `json:"has_more"`
			PageToken string          `json:"page_token"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &resp) != nil || resp.Data.Bots == nil || resp.Data.HasMore || resp.Data.PageToken != "" {
		return nil, errors.New("cannot verify the complete group bot list")
	}
	return resp.Data.Bots, nil
}

func (b *cliFeishuBridge) ListChatMessages(ctx context.Context, chatID string, pageSize int) ([]feishuChatMessage, error) {
	if pageSize <= 0 {
		pageSize = 20
	}
	raw, err := runLarkCLIJSON(ctx, 20*time.Second,
		"im", "+chat-messages-list", "--as", "user",
		"--chat-id", chatID,
		"--order", "desc",
		"--page-size", strconv.Itoa(pageSize),
		"--no-reactions",
		"--format", "json",
	)
	if err != nil {
		return nil, err
	}
	return parseFeishuChatMessagesResponse(raw)
}

func parseFeishuChatMessagesResponse(raw []byte) ([]feishuChatMessage, error) {
	var resp struct {
		Data struct {
			Messages []feishuChatMessage `json:"messages"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, errLarkInvalidJSON
	}
	// lark-cli is called with --order desc; reverse to chronological order so same-minute
	// messages without message_position still preserve oldest-first order.
	return reverseFeishuMessages(resp.Data.Messages), nil
}

func reverseFeishuMessages(msgs []feishuChatMessage) []feishuChatMessage {
	if len(msgs) <= 1 {
		return msgs
	}
	out := append([]feishuChatMessage(nil), msgs...)
	reverseFeishuMessagesInPlace(out)
	return out
}

func reverseFeishuMessagesInPlace(msgs []feishuChatMessage) {
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
}

func isFeishuMessagesDescending(msgs []feishuChatMessage) bool {
	asc, desc := 0, 0
	var prevTime string
	for _, m := range msgs {
		ts := strings.TrimSpace(m.CreateTime)
		if ts == "" {
			continue
		}
		if prevTime != "" && ts != prevTime {
			if prevTime > ts {
				desc++
			} else {
				asc++
			}
		}
		prevTime = ts
	}
	return desc > asc
}

func sortFeishuMessagesChronological(msgs []feishuChatMessage) []feishuChatMessage {
	ordered := append([]feishuChatMessage(nil), msgs...)
	if len(ordered) <= 1 {
		return ordered
	}
	if isFeishuMessagesDescending(ordered) {
		reverseFeishuMessagesInPlace(ordered)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		pi, pj := ordered[i].MessagePosition, ordered[j].MessagePosition
		if pi > 0 && pj > 0 && pi != pj {
			return pi < pj
		}
		if ordered[i].CreateTime != ordered[j].CreateTime {
			return ordered[i].CreateTime < ordered[j].CreateTime
		}
		return false
	})
	return ordered
}

func (b *cliFeishuBridge) InviteBotToChat(ctx context.Context, chatID, botAppID string) (bool, []string, error) {
	if strings.TrimSpace(chatID) == "" || strings.TrimSpace(botAppID) == "" {
		return false, nil, fmt.Errorf("chat_id and bot_app_id are required")
	}
	raw, err := runLarkRequest(ctx, 25*time.Second,
		[]string{"im", "chat.members", "create", "--as", "user", "--format", "json"},
		map[string]string{"chat_id": chatID, "member_id_type": "app_id", "succeed_type": "1"},
		map[string]any{"id_list": []string{botAppID}},
	)
	if err != nil {
		return false, nil, err
	}
	var resp struct {
		Data *struct {
			InvalidIDList []string `json:"invalid_id_list"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &resp) != nil || resp.Data == nil {
		return false, nil, errLarkInvalidJSON
	}
	for _, invalid := range resp.Data.InvalidIDList {
		if strings.TrimSpace(invalid) == botAppID {
			return false, resp.Data.InvalidIDList, nil
		}
	}
	return true, resp.Data.InvalidIDList, nil
}

func (b *cliFeishuBridge) DownloadMessageImage(ctx context.Context, messageID, fileKey, destDir string) (string, error) {
	messageID = strings.TrimSpace(messageID)
	fileKey = strings.TrimSpace(fileKey)
	if !strictOmMsgIDRe.MatchString(messageID) || !strictImgKeyRe.MatchString(fileKey) {
		return "", fmt.Errorf("invalid message_id or file_key")
	}
	if strings.TrimSpace(destDir) == "" {
		return "", fmt.Errorf("destDir is required")
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cctx, resolveLarkCliBin(),
		"im", "+messages-resources-download",
		"--as", "user",
		"--message-id", messageID,
		"--file-key", fileKey,
		"--type", "image",
		"--output", fileKey,
		"--format", "json",
	)
	cmd.Dir = destDir
	cmd.Env = buildLarkSubprocessEnv()
	stdout := boundedOutput{max: maxLarkResponseBytes}
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", errLarkFailed
	}
	savedPath := resolveSavedImagePath(destDir, fileKey, stdout.buf.String())
	if savedPath == "" {
		return "", errors.New("download failed. Check attachment permissions")
	}
	return savedPath, nil
}

func defaultAttachmentsRoot() string {
	return filepath.Join(defaultDataDir(), "attachments")
}

func sanitizeAttachmentSegment(raw string) string {
	s := strings.Trim(nonSafeSegRe.ReplaceAllString(strings.TrimSpace(raw), "_"), "_")
	if len(s) > 80 {
		s = s[:80]
	}
	if s == "" {
		return "misc"
	}
	return s
}

func resolveSavedImagePath(destDir, fileKey, stdout string) string {
	absDir, err := filepath.Abs(destDir)
	if err != nil {
		return ""
	}
	checkInside := func(candidate string) string {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			return ""
		}
		var abs string
		if filepath.IsAbs(candidate) {
			abs = filepath.Clean(candidate)
		} else {
			abs = filepath.Clean(filepath.Join(absDir, candidate))
		}
		if !strings.HasPrefix(abs, absDir+string(filepath.Separator)) && abs != absDir {
			return ""
		}
		if st, err := os.Lstat(abs); err == nil && st.Mode().IsRegular() {
			return abs
		}
		return ""
	}

	raw := strings.TrimSpace(stdout)
	if raw != "" {
		if idx := strings.IndexByte(raw, '{'); idx >= 0 {
			raw = raw[idx:]
		}
		var parsed map[string]any
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			target := parsed
			if d, ok := parsed["data"].(map[string]any); ok {
				target = d
			}
			for _, k := range []string{"saved_path", "output_path", "output", "path", "file_path", "filename"} {
				if v, ok := target[k].(string); ok {
					if found := checkInside(v); found != "" {
						return found
					}
				}
			}
		}
	}

	if exact := checkInside(fileKey); exact != "" {
		return exact
	}
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == fileKey || strings.HasPrefix(name, fileKey+".") {
			if found := checkInside(name); found != "" {
				return found
			}
		}
	}
	return ""
}

func pruneOldAttachments(rootDir string, maxAge time.Duration, now time.Time) int {
	if strings.TrimSpace(rootDir) == "" {
		return 0
	}
	cutoff := now.Add(-maxAge)
	removed := 0
	var walk func(dir string, isRoot bool)
	walk = func(dir string, isRoot bool) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			full := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				walk(full, false)
				if rem, err := os.ReadDir(full); err == nil && len(rem) == 0 {
					if st, err := os.Stat(full); err == nil && st.ModTime().Before(cutoff) {
						_ = os.Remove(full)
					}
				}
				continue
			}
			if st, err := os.Stat(full); err == nil && st.ModTime().Before(cutoff) {
				if os.Remove(full) == nil {
					removed++
				}
			}
		}
		_ = isRoot
	}
	walk(rootDir, true)
	return removed
}

func extractImageKeysFromMessage(msgType, content string) []string {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	var keys []string
	seen := map[string]bool{}
	add := func(cand string) {
		c := strings.TrimSpace(cand)
		if !strictImgKeyRe.MatchString(c) || seen[c] {
			return
		}
		seen[c] = true
		keys = append(keys, c)
	}
	scanText := func(txt string) {
		for _, m := range markdownImageRe.FindAllStringSubmatch(txt, -1) {
			if len(m) > 1 {
				add(m[1])
			}
		}
		for _, m := range bracketImageRe.FindAllStringSubmatch(txt, -1) {
			if len(m) > 1 {
				add(m[1])
			}
		}
	}

	var parsed any
	if strings.HasPrefix(strings.TrimSpace(content), "{") && json.Unmarshal([]byte(content), &parsed) == nil {
		var walk func(node any)
		walk = func(node any) {
			switch v := node.(type) {
			case string:
				scanText(v)
			case []any:
				for _, item := range v {
					walk(item)
				}
			case map[string]any:
				if imgKey, ok := v["image_key"].(string); ok {
					add(imgKey)
				}
				if txt, ok := v["text"].(string); ok {
					scanText(txt)
				}
				for _, sub := range v {
					switch sub.(type) {
					case map[string]any, []any:
						walk(sub)
					}
				}
			}
		}
		walk(parsed)
	} else {
		scanText(content)
	}

	if strings.EqualFold(strings.TrimSpace(msgType), "image") && len(keys) == 0 {
		for _, m := range rawImageKeyRe.FindAllString(content, -1) {
			add(m)
		}
	}
	return keys
}

func extractFeishuImageRefs(msgs []feishuChatMessage, target *feishuChatMessage, maxCount int) []feishuImageRef {
	if maxCount <= 0 {
		return nil
	}
	var out []feishuImageRef
	seen := map[string]bool{}
	addRef := func(msgID, fileKey string) {
		msgID = strings.TrimSpace(msgID)
		fileKey = strings.TrimSpace(fileKey)
		if !strictOmMsgIDRe.MatchString(msgID) || !strictImgKeyRe.MatchString(fileKey) {
			return
		}
		if seen[fileKey] || len(out) >= maxCount {
			return
		}
		seen[fileKey] = true
		out = append(out, feishuImageRef{MessageID: msgID, FileKey: fileKey})
	}

	if target != nil && !target.Deleted {
		for _, k := range extractImageKeysFromMessage(target.MsgType, target.Content) {
			addRef(target.MessageID, k)
		}
	}

	// Flatten chronologically and take latest 8 messages (+ thread replies), then scan newest-first.
	ordered := sortFeishuMessagesChronological(msgs)
	var flat []feishuChatMessage
	for _, m := range ordered {
		if !m.Deleted {
			flat = append(flat, m)
		}
		for _, r := range sortFeishuMessagesChronological(m.ThreadReplies) {
			if r.Deleted {
				continue
			}
			flat = append(flat, r)
		}
	}
	if len(flat) > 8 {
		flat = flat[len(flat)-8:]
	}
	for i := len(flat) - 1; i >= 0 && len(out) < maxCount; i-- {
		m := flat[i]
		for _, k := range extractImageKeysFromMessage(m.MsgType, m.Content) {
			addRef(m.MessageID, k)
			if len(out) >= maxCount {
				break
			}
		}
	}
	return out
}

func downloadFeishuImages(ctx context.Context, bridge feishuBridge, rootDir, subdirKey string, refs []feishuImageRef) ([]string, []string) {
	if bridge == nil || len(refs) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(rootDir) == "" {
		rootDir = defaultAttachmentsRoot()
	}
	if !noAttachmentSymlinksWithin(rootDir, rootDir) {
		return nil, []string{"unsafe_attachment_root"}
	}
	_ = pruneOldAttachments(rootDir, attachmentRetention, time.Now())
	destDir := filepath.Join(rootDir, sanitizeAttachmentSegment(subdirKey))
	if !noAttachmentSymlinksWithin(rootDir, destDir) {
		return nil, []string{"unsafe_attachment_path"}
	}
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return nil, []string{fmt.Sprintf("mkdir:%v", err)}
	}
	batchDir, err := os.MkdirTemp(destDir, "batch-")
	if err != nil {
		return nil, []string{fmt.Sprintf("mkdirtemp:%v", err)}
	}
	if !noAttachmentSymlinksWithin(rootDir, batchDir) {
		return nil, []string{"unsafe_attachment_path"}
	}
	absDir, err := filepath.Abs(batchDir)
	if err != nil {
		return nil, []string{fmt.Sprintf("abs:%v", err)}
	}

	seen := map[string]bool{}
	var saved []string
	var errs []string
	for _, ref := range refs {
		if len(saved) >= maxImagesPerTrigger {
			break
		}
		key := strings.TrimSpace(ref.FileKey)
		msgID := strings.TrimSpace(ref.MessageID)
		if key == "" || msgID == "" || seen[key] {
			continue
		}
		seen[key] = true
		p, dlErr := bridge.DownloadMessageImage(ctx, msgID, key, absDir)
		if dlErr != nil {
			errs = append(errs, fmt.Sprintf("%s:%v", key, dlErr))
			continue
		}
		absPath, absErr := filepath.Abs(p)
		if absErr != nil || (!strings.HasPrefix(absPath, absDir+string(filepath.Separator)) && absPath != absDir) || !noAttachmentSymlinksWithin(rootDir, absPath) {
			errs = append(errs, fmt.Sprintf("%s:invalid_path", key))
			continue
		}
		st, statErr := os.Lstat(absPath)
		if statErr != nil || !st.Mode().IsRegular() {
			errs = append(errs, fmt.Sprintf("%s:invalid_path", key))
			continue
		}
		if st.Size() <= 0 {
			_ = os.Remove(absPath)
			errs = append(errs, fmt.Sprintf("%s:empty_or_missing", key))
			continue
		}
		if st.Size() > maxImageBytes {
			_ = os.Remove(absPath)
			errs = append(errs, fmt.Sprintf("%s:exceeds_10mb(%d)", key, st.Size()))
			continue
		}
		saved = append(saved, absPath)
	}
	return saved, errs
}

func splitAttachmentsSection(text string) (string, string) {
	idx := strings.Index(text, attachmentsSectionHeader)
	if idx < 0 {
		return text, ""
	}
	body := strings.TrimSpace(text[:idx])
	block := strings.TrimSpace(text[idx:])
	return body, block
}

func inspectGroupChatForBot(ctx context.Context, bridge feishuBridge, chatID, botAppID string) (*groupChatInspection, error) {
	if !validFeishuOpenChatIDRe.MatchString(chatID) || strings.TrimSpace(botAppID) == "" {
		return nil, errors.New("set a valid group and bot ID")
	}
	info, err := bridge.GetChatInfo(ctx, chatID)
	if err != nil || !info.validFor(chatID) {
		return nil, errors.New("cannot verify the target group")
	}
	present, err := groupHasBot(ctx, bridge, chatID, botAppID)
	if err != nil {
		return nil, err
	}
	return &groupChatInspection{ChatID: chatID, ChatName: info.Name, ZhName: info.ZhName, EnName: info.EnName, IsExternal: info.External, MemberCount: info.MemberCount, BotAlreadyInChat: present}, nil
}

func groupHasBot(ctx context.Context, bridge feishuBridge, chatID, botAppID string) (bool, error) {
	bots, err := bridge.ListChatBots(ctx, chatID)
	if err != nil || bots == nil {
		return false, errors.New("cannot verify the group bot list")
	}
	for _, bot := range bots {
		if strings.TrimSpace(bot.AppID) == "" && strings.TrimSpace(bot.MemberID) == "" && strings.TrimSpace(bot.ID) == "" {
			return false, errors.New("incomplete group bot identity")
		}
		if botAppID != "" && (bot.AppID == botAppID || bot.MemberID == botAppID || bot.ID == botAppID) {
			return true, nil
		}
	}
	return false, nil
}

// --- Watcher State & Audit Log ---

type mentionWatcherState struct {
	Initialized     bool     `json:"initialized,omitempty"`
	Version         int      `json:"v"`
	LastRowID       int64    `json:"last_row_id"`
	ProcessedMsgIDs []string `json:"processed_msg_ids"`
	UpdatedAt       string   `json:"updated_at"`
}

type mentionAuditEntry struct {
	TS            string `json:"ts"`
	Action        string `json:"action"`
	Reason        string `json:"reason,omitempty"`
	RowID         int64  `json:"row_id,omitempty"`
	NumericChatID string `json:"numeric_chat_id,omitempty"`
	ChatID        string `json:"chat_id,omitempty"`
	ChatName      string `json:"chat_name,omitempty"`
	NumericMsgID  string `json:"numeric_msg_id,omitempty"`
	MessageID     string `json:"message_id,omitempty"`
	ThreadID      string `json:"thread_id,omitempty"`
	SenderName    string `json:"sender_name,omitempty"`
	Delivery      string `json:"delivery,omitempty"`
	Error         string `json:"error,omitempty"`
}

type mentionDryRunResult struct {
	Action           string   `json:"action"`
	Reason           string   `json:"reason,omitempty"`
	NumericChatID    string   `json:"numeric_chat_id"`
	OpenChatID       string   `json:"open_chat_id,omitempty"`
	DisplayChatName  string   `json:"display_chat_name,omitempty"`
	NumericMsgID     string   `json:"numeric_msg_id"`
	OpenMsgID        string   `json:"open_msg_id,omitempty"`
	ThreadID         string   `json:"thread_id,omitempty"`
	BotAlreadyInChat bool     `json:"bot_already_in_chat"`
	MemberCount      int      `json:"member_count,omitempty"`
	IsExternal       bool     `json:"is_external,omitempty"`
	AlreadyReplied   bool     `json:"already_replied,omitempty"`
	RepliedBy        string   `json:"replied_by,omitempty"`
	ContextLines     []string `json:"context_lines,omitempty"`
	AttachmentPaths  []string `json:"attachment_paths,omitempty"`
}

type assistantEventHub interface {
	AssistantEvent(ctx context.Context, p wire.AssistantEventParams) (wire.AssistantEventResult, error)
}

type mentionWatcher struct {
	cfg             extConfig
	policy          *mentionPolicyLoader
	db              archiveDBReader
	feishu          feishuBridge
	sender          assistantEventSender
	statePath       string
	auditPath       string
	attachmentsRoot string
	pollEvery       time.Duration

	mu              sync.Mutex
	stateLoaded     bool
	state           mentionWatcherState
	processedSet    map[string]bool
	lastFingerprint string
	retryCounts     map[string]int
}

func newMentionWatcher(cfg extConfig, policy *mentionPolicyLoader, db archiveDBReader, feishu feishuBridge, sender assistantEventSender) *mentionWatcher {
	cfg.normalize()
	baseDir := filepath.Dir(cfg.ArchiveDBPath)
	if baseDir == "" || baseDir == "." {
		if home := resolveUserHomeDir(); home != "" {
			baseDir = filepath.Join(home, ".feishu-oncall")
		} else {
			baseDir = filepath.Join(os.TempDir(), ".feishu-oncall")
		}
	}
	return &mentionWatcher{
		cfg:             cfg,
		policy:          policy,
		db:              db,
		feishu:          feishu,
		sender:          sender,
		statePath:       filepath.Join(baseDir, "mention-watcher-state.json"),
		auditPath:       filepath.Join(baseDir, "mention-router.log"),
		attachmentsRoot: cfg.AttachmentsDir(),
		pollEvery:       defaultMentionPollInterval,
		processedSet:    map[string]bool{},
		retryCounts:     map[string]int{},
	}
}

func (w *mentionWatcher) Start(ctx context.Context) {
	if !w.cfg.MentionWatcherEnabled {
		return
	}
	go w.loop(ctx)
}

func (w *mentionWatcher) loop(ctx context.Context) {
	// Startup grace avoids firing during brief conformance checks (exttest / personad extension test).
	select {
	case <-ctx.Done():
		return
	case <-time.After(3 * time.Second):
	}
	_ = w.pollOnce(ctx)

	every := w.pollEvery
	if every <= 0 {
		every = defaultMentionPollInterval
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = w.pollOnce(ctx)
		}
	}
}

func (w *mentionWatcher) loadStateLocked() {
	if w.stateLoaded {
		return
	}
	w.state = mentionWatcherState{
		Version: 1,
	}
	w.processedSet = map[string]bool{}
	raw, err := os.ReadFile(w.statePath)
	if err == nil {
		var st mentionWatcherState
		if json.Unmarshal(raw, &st) == nil {
			w.state = st
			for _, id := range st.ProcessedMsgIDs {
				if id != "" {
					w.processedSet[id] = true
				}
			}
		}
	}
	w.stateLoaded = true
}

func (w *mentionWatcher) saveStateLocked() error {
	w.state.Version = 1
	w.state.UpdatedAt = time.Now().Format(time.RFC3339)
	if len(w.state.ProcessedMsgIDs) > maxProcessedMsgIDs {
		excess := len(w.state.ProcessedMsgIDs) - maxProcessedMsgIDs
		for _, evicted := range w.state.ProcessedMsgIDs[:excess] {
			delete(w.processedSet, evicted)
		}
		w.state.ProcessedMsgIDs = append([]string(nil), w.state.ProcessedMsgIDs[excess:]...)
	}
	if err := os.MkdirAll(filepath.Dir(w.statePath), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(w.state, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := w.statePath + ".tmp." + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, w.statePath)
}

func (w *mentionWatcher) markProcessedLocked(msgID string) {
	if msgID == "" || w.processedSet[msgID] {
		return
	}
	w.processedSet[msgID] = true
	w.state.ProcessedMsgIDs = append(w.state.ProcessedMsgIDs, msgID)
}

func (w *mentionWatcher) appendAudit(entry mentionAuditEntry) {
	if w.auditPath == "" {
		return
	}
	entry.TS = time.Now().Format(time.RFC3339)
	raw, err := json.Marshal(entry)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(w.auditPath), 0o700)
	f, err := os.OpenFile(w.auditPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(raw, '\n'))
}

func dbFileFingerprint(dbPath string) string {
	var parts []string
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		st, err := os.Stat(p)
		if err != nil {
			parts = append(parts, "missing")
			continue
		}
		parts = append(parts, fmt.Sprintf("%d:%d", st.ModTime().UnixNano(), st.Size()))
	}
	return strings.Join(parts, "|")
}

func (w *mentionWatcher) pollOnce(ctx context.Context) error {
	if _, err := os.Stat(w.cfg.ArchiveDBPath); err != nil {
		return nil
	}

	w.mu.Lock()
	w.loadStateLocked()
	lastRowID := w.state.LastRowID
	initialized := lastRowID > 0 || w.state.Initialized
	fp := dbFileFingerprint(w.cfg.ArchiveDBPath)
	retryPending := len(w.retryCounts) > 0
	if initialized && fp == w.lastFingerprint && !retryPending {
		w.mu.Unlock()
		return nil
	}
	w.mu.Unlock()

	// First run without watermark: initialize to MAX(id), NEVER replay historical messages!
	if !initialized {
		maxID, err := w.db.MaxRowID(ctx, w.cfg.ArchiveDBPath)
		if err != nil {
			return err
		}
		w.mu.Lock()
		w.state.LastRowID = maxID
		w.state.Initialized = true
		w.lastFingerprint = fp
		_ = w.saveStateLocked()
		w.mu.Unlock()
		w.appendAudit(mentionAuditEntry{
			Action: "init_watermark",
			RowID:  maxID,
			Reason: "initialized_to_max_row_id_no_replay",
		})
		return nil
	}

	const batchSize = 100
	msgs, err := w.db.FetchMessagesAfter(ctx, w.cfg.ArchiveDBPath, lastRowID, batchSize)
	if err != nil {
		return err
	}
	if len(msgs) == 0 {
		w.mu.Lock()
		w.lastFingerprint = fp
		w.mu.Unlock()
		return nil
	}

	var highestSafeRowID = lastRowID
	blockedAdvance := false

	for _, msg := range msgs {
		if ctx.Err() != nil {
			break
		}
		w.mu.Lock()
		alreadySeen := w.processedSet[msg.MsgID]
		w.mu.Unlock()

		if alreadySeen {
			if !blockedAdvance && msg.RowID > highestSafeRowID {
				highestSafeRowID = msg.RowID
			}
			continue
		}

		// Quick non-mention / non-group / self / system skips (no audit noise).
		if !isCandidateOwnerMention(msg, w.cfg.OwnerNumericID) {
			if !blockedAdvance && msg.RowID > highestSafeRowID {
				highestSafeRowID = msg.RowID
			}
			continue
		}

		res := w.evaluateMention(ctx, msg, false)

		if res.Action != "deliver" && res.Action != "review" {
			w.appendAudit(mentionAuditEntry{
				Action:        res.Action,
				Reason:        res.Reason,
				RowID:         msg.RowID,
				NumericChatID: msg.ChatID,
				ChatID:        res.OpenChatID,
				ChatName:      nonEmpty(res.DisplayChatName, msg.ChatName),
				NumericMsgID:  msg.MsgID,
				MessageID:     res.OpenMsgID,
				ThreadID:      res.ThreadID,
				SenderName:    msg.SenderName,
			})
			w.mu.Lock()
			w.markProcessedLocked(msg.MsgID)
			delete(w.retryCounts, msg.MsgID)
			if !blockedAdvance && msg.RowID > highestSafeRowID {
				highestSafeRowID = msg.RowID
			}
			_ = w.saveStateLocked()
			w.mu.Unlock()
			continue
		}

		// Deliver directly to Persona Main Agent via native assistant.event
		if w.sender == nil {
			w.appendAudit(mentionAuditEntry{
				Action:        "error",
				Reason:        "no_hub_sender",
				RowID:         msg.RowID,
				NumericChatID: msg.ChatID,
				ChatID:        res.OpenChatID,
				ChatName:      res.DisplayChatName,
				NumericMsgID:  msg.MsgID,
				MessageID:     res.OpenMsgID,
				SenderName:    msg.SenderName,
			})
			w.mu.Lock()
			w.markProcessedLocked(msg.MsgID)
			if !blockedAdvance && msg.RowID > highestSafeRowID {
				highestSafeRowID = msg.RowID
			}
			_ = w.saveStateLocked()
			w.mu.Unlock()
			continue
		}

		var routingPrefs string
		if w.policy != nil {
			routingPrefs = w.policy.Load().RoutingPreferences()
		}
		var params wire.AssistantEventParams
		if res.Action == "review" {
			params = archiveReviewNotice(msg.RowID)
		} else {
			params = buildMentionAssistantEvent(w.cfg, msg, res, routingPrefs)
		}
		evRes, sendErr := w.sender.sendEvent(ctx, conversationTarget{chatID: res.OpenChatID, threadID: res.ThreadID}, params)
		if sendErr != nil {
			retryable := isRetryableAssistantEventErr(sendErr)
			w.mu.Lock()
			attempts := w.retryCounts[msg.MsgID] + 1
			if retryable && attempts < maxMentionRetryAttempts {
				w.retryCounts[msg.MsgID] = attempts
				blockedAdvance = true
				w.mu.Unlock()
				w.appendAudit(mentionAuditEntry{
					Action:        "retry",
					Reason:        fmt.Sprintf("assistant_event_retry_%d", attempts),
					RowID:         msg.RowID,
					NumericChatID: msg.ChatID,
					ChatID:        res.OpenChatID,
					ChatName:      res.DisplayChatName,
					NumericMsgID:  msg.MsgID,
					MessageID:     res.OpenMsgID,
					ThreadID:      res.ThreadID,
					SenderName:    msg.SenderName,
					Error:         truncRunes(sendErr.Error(), 240),
				})
				continue
			}
			delete(w.retryCounts, msg.MsgID)
			w.markProcessedLocked(msg.MsgID)
			if !blockedAdvance && msg.RowID > highestSafeRowID {
				highestSafeRowID = msg.RowID
			}
			_ = w.saveStateLocked()
			w.mu.Unlock()
			w.appendAudit(mentionAuditEntry{
				Action:        "error",
				Reason:        "assistant_event_failed",
				RowID:         msg.RowID,
				NumericChatID: msg.ChatID,
				ChatID:        res.OpenChatID,
				ChatName:      res.DisplayChatName,
				NumericMsgID:  msg.MsgID,
				MessageID:     res.OpenMsgID,
				ThreadID:      res.ThreadID,
				SenderName:    msg.SenderName,
				Error:         truncRunes(sendErr.Error(), 240),
			})
			continue
		}

		auditAction, auditReason := "delivered", "assistant_event_sent"
		if res.Action == "review" {
			auditAction, auditReason = res.Action, res.Reason
		}
		w.appendAudit(mentionAuditEntry{
			Action:        auditAction,
			Reason:        auditReason,
			RowID:         msg.RowID,
			NumericChatID: msg.ChatID,
			ChatID:        res.OpenChatID,
			ChatName:      res.DisplayChatName,
			NumericMsgID:  msg.MsgID,
			MessageID:     res.OpenMsgID,
			ThreadID:      res.ThreadID,
			SenderName:    msg.SenderName,
			Delivery:      string(evRes.Delivery),
		})
		w.mu.Lock()
		delete(w.retryCounts, msg.MsgID)
		w.markProcessedLocked(msg.MsgID)
		if !blockedAdvance && msg.RowID > highestSafeRowID {
			highestSafeRowID = msg.RowID
		}
		_ = w.saveStateLocked()
		w.mu.Unlock()
	}

	w.mu.Lock()
	if highestSafeRowID > w.state.LastRowID {
		w.state.LastRowID = highestSafeRowID
	}
	// A full page does not prove the input is drained. A quiet DB must
	// still be read on the next tick until the last page is consumed.
	w.lastFingerprint = ""
	err = w.saveStateLocked()
	if err == nil && len(msgs) < batchSize && !blockedAdvance && ctx.Err() == nil {
		w.lastFingerprint = fp
	}
	w.mu.Unlock()
	return err
}

// EvaluateMessageDryRun runs the full L0 gate + read-only lark-cli resolution without mutating state or emitting events.
func (w *mentionWatcher) EvaluateMessageDryRun(ctx context.Context, msg archiveMessage) mentionDryRunResult {
	if !isCandidateOwnerMention(msg, w.cfg.OwnerNumericID) {
		return mentionDryRunResult{
			Action:          "skipped",
			Reason:          "not_group_owner_mention",
			NumericChatID:   msg.ChatID,
			DisplayChatName: msg.ChatName,
			NumericMsgID:    msg.MsgID,
		}
	}
	return w.evaluateMention(ctx, msg, true)
}

// An unresolved archive row must never turn into a routable group event.
func archiveReviewNotice(rowID int64) wire.AssistantEventParams {
	return wire.AssistantEventParams{
		Key:        fmt.Sprintf("feishu-archive-review:%d", rowID),
		Severity:   wire.AssistantEventSeverityInfo,
		Title:      "Verify an archived mention",
		Body:       fmt.Sprintf("The original group and message could not be verified for archive row %d. Check the source manually.", rowID),
		ActionHint: "Notify the owner only. Do not open a case, invite, reply or infer a destination.",
		State:      wire.AssistantEventState("received"),
		Replace:    wire.AssistantEventReplaceFalse,
	}
}

func (w *mentionWatcher) evaluateMention(ctx context.Context, msg archiveMessage, dryRun bool) mentionDryRunResult {
	res := mentionDryRunResult{
		NumericChatID:   msg.ChatID,
		DisplayChatName: msg.ChatName,
		NumericMsgID:    msg.MsgID,
	}
	policy := w.policy.Load()

	// L0 Step 1: Sender / Bot filter
	if ignored, reason := policy.CheckSenderIgnored(msg.SenderID, msg.SenderName); ignored {
		res.Action = "blocked"
		res.Reason = reason
		return res
	}

	// L0 Step 2: Chat ID (numeric) & Chat Name / Keyword hard blacklist (0 lark-cli calls, 0 tokens!)
	if blocked, reason := policy.CheckChatBlocked(msg.ChatID, "", msg.ChatName); blocked {
		res.Action = "blocked"
		res.Reason = reason
		return res
	}

	// L0 Step 3: Ignore text markers
	if ignored, reason := policy.CheckTextIgnored(msg.Content); ignored {
		res.Action = "blocked"
		res.Reason = reason
		return res
	}

	// L0 Step 4: Local DB check whether owner or diagnostic bot already replied after this message
	if !dryRun && w.db != nil && msg.RowID > 0 {
		botNames := []string{w.cfg.BotName, "诊断助手"}
		for _, peerName := range w.cfg.ParsedPeerBots() {
			botNames = append(botNames, peerName)
		}
		if replied, who, err := w.db.HasSubsequentReply(ctx, w.cfg.ArchiveDBPath, msg.ChatID, msg.RowID, w.cfg.OwnerNumericID, botNames); err == nil && replied {
			res.Action = "skipped"
			res.Reason = "already_replied_local:" + who
			res.AlreadyReplied = true
			res.RepliedBy = who
			return res
		}
	}

	// Archive names and old cache entries are never evidence of group identity.
	review := mentionDryRunResult{Action: "review", Reason: "unverified_archive_target"}
	openChatID := msg.ChatID
	if !validFeishuOpenChatIDRe.MatchString(openChatID) || !strictOmMsgIDRe.MatchString(msg.MsgID) {
		return review
	}
	if allowed, reason := policy.CheckChatAllowed("", openChatID); !allowed {
		res.Action = "blocked"
		res.Reason = "post_resolve_" + reason
		return res
	}
	info, err := w.feishu.GetChatInfo(ctx, openChatID)
	if err != nil || !info.validFor(openChatID) {
		return review
	}
	if blocked, reason := policy.CheckChatBlocked("", openChatID, info.Name, info.ZhName, info.EnName); blocked {
		res.Action = "blocked"
		res.Reason = "post_resolve_" + reason
		return res
	}
	if info.External {
		res.Action = "blocked"
		res.Reason = "external_group"
		return res
	}
	if w.cfg.MaxGroupMembers > 0 && info.MemberCount > w.cfg.MaxGroupMembers {
		res.Action = "blocked"
		res.Reason = fmt.Sprintf("member_limit(%d>%d)", info.MemberCount, w.cfg.MaxGroupMembers)
		return res
	}
	name := strings.TrimSpace(msg.ChatName)
	if name == "" || (name != info.Name && name != info.ZhName && name != info.EnName) {
		return review
	}
	present, err := groupHasBot(ctx, w.feishu, openChatID, w.cfg.AppID)
	if err != nil {
		return review
	}
	feishuMsgs, err := w.feishu.ListChatMessages(ctx, openChatID, 20)
	if err != nil {
		return review
	}
	matchedMsg, replied, repliedBy := matchFeishuMessageAndReplies(feishuMsgs, msg, w.cfg.OwnerOpenID, w.cfg.AppID)
	if matchedMsg == nil {
		return review
	}
	res.OpenChatID = openChatID
	res.OpenMsgID = matchedMsg.MessageID
	res.ThreadID = matchedMsg.ThreadID
	res.DisplayChatName = nonEmpty(info.ZhName, info.Name)
	res.MemberCount = info.MemberCount
	res.BotAlreadyInChat = present
	res.AlreadyReplied = replied
	res.RepliedBy = repliedBy
	if replied && !dryRun {
		res.Action = "skipped"
		res.Reason = "already_replied_feishu:" + repliedBy
		return res
	}
	res.ContextLines = extractRecentContextLines(feishuMsgs, 8)

	// Best-effort image download into isolated public attachments dir (never blocks event delivery).
	if !dryRun && len(feishuMsgs) > 0 {
		refs := extractFeishuImageRefs(feishuMsgs, matchedMsg, maxImagesPerTrigger)
		if len(refs) > 0 {
			subdir := triggerScope{openChatID, res.ThreadID, res.OpenMsgID}.segment()
			saved, dlErrs := downloadFeishuImages(ctx, w.feishu, w.attachmentsRoot, subdir, refs)
			res.AttachmentPaths = saved
			if len(dlErrs) > 0 {
				w.appendAudit(mentionAuditEntry{
					Action:        "image_download_warn",
					Reason:        truncRunes(strings.Join(dlErrs, "; "), 240),
					RowID:         msg.RowID,
					NumericChatID: msg.ChatID,
					ChatID:        openChatID,
					ChatName:      res.DisplayChatName,
					NumericMsgID:  msg.MsgID,
					MessageID:     res.OpenMsgID,
					ThreadID:      res.ThreadID,
				})
			}
		}
	}

	res.Action = "deliver"
	res.Reason = "passed_l0_gate"
	return res
}

func isCandidateOwnerMention(msg archiveMessage, ownerNumericID string) bool {
	if msg.ChatType != 2 {
		return false
	}
	if msg.MsgType == 6 || strings.EqualFold(strings.TrimSpace(msg.MsgTypeName), "SYSTEM") || strings.TrimSpace(msg.SenderID) == "1" {
		return false
	}
	ownerNumericID = strings.TrimSpace(ownerNumericID)
	if ownerNumericID == "" {
		return false
	}
	if strings.TrimSpace(msg.SenderID) == ownerNumericID {
		return false
	}
	return contentDataMentionsOwner(msg.ContentData, ownerNumericID)
}

func contentDataMentionsOwner(contentData, ownerNumericID string) bool {
	if strings.TrimSpace(contentData) == "" || strings.TrimSpace(ownerNumericID) == "" {
		return false
	}
	var parsed map[string]any
	d := json.NewDecoder(strings.NewReader(contentData))
	d.UseNumber()
	if d.Decode(&parsed) != nil || d.Decode(new(any)) != io.EOF {
		return false
	}
	rawList, ok := parsed["_archive_mention_ids"]
	if !ok || rawList == nil {
		return false
	}
	items, ok := rawList.([]any)
	if !ok {
		return false
	}
	for _, item := range items {
		switch v := item.(type) {
		case string:
			if strings.TrimSpace(v) == ownerNumericID {
				return true
			}
		case json.Number:
			if v.String() == ownerNumericID {
				return true
			}
		}
	}
	return false
}

func matchFeishuMessageAndReplies(feishuMsgs []feishuChatMessage, target archiveMessage, ownerOpenID, botAppID string) (*feishuChatMessage, bool, string) {
	// Require a unique exact ID, matching text and owner mention. A mixed
	// history is unusable, including any foreign nested replies.
	var flat []feishuChatMessage
	for _, m := range sortFeishuMessagesChronological(feishuMsgs) {
		if m.ChatID != target.ChatID {
			return nil, false, ""
		}
		if !m.Deleted {
			flat = append(flat, m)
		}
		for _, r := range sortFeishuMessagesChronological(m.ThreadReplies) {
			if r.ChatID != target.ChatID || len(r.ThreadReplies) > 0 {
				return nil, false, ""
			}
			if !m.Deleted && !r.Deleted {
				flat = append(flat, r)
			}
		}
	}
	match := -1
	for i, m := range flat {
		if m.MessageID != target.MsgID {
			continue
		}
		if match >= 0 || strings.TrimSpace(target.Content) == "" || strings.TrimSpace(m.Content) != strings.TrimSpace(target.Content) || !mentionsOpenID(m.Mentions, ownerOpenID) || !senderMatches(m.Sender, normalizeName(target.SenderName)) {
			return nil, false, ""
		}
		match = i
	}
	if match < 0 {
		return nil, false, ""
	}
	matched := flat[match]
	// Check replies inside matched message's own thread_replies first
	for _, r := range matched.ThreadReplies {
		if r.Deleted {
			continue
		}
		if who := replyActorLabel(r.Sender, ownerOpenID, botAppID); who != "" {
			return &matched, true, who
		}
	}
	// Check subsequent messages in the same thread (or same chat if non-threaded)
	for _, next := range flat[match+1:] {
		if matched.ThreadID != "" && next.ThreadID != "" && next.ThreadID != matched.ThreadID {
			continue
		}
		if who := replyActorLabel(next.Sender, ownerOpenID, botAppID); who != "" {
			return &matched, true, who
		}
	}
	return &matched, false, ""
}

func replyActorLabel(s feishuSender, ownerOpenID, botAppID string) string {
	if ownerOpenID != "" && strings.TrimSpace(s.ID) == ownerOpenID {
		return "owner:" + nonEmpty(s.Name, ownerOpenID)
	}
	if botAppID != "" && strings.TrimSpace(s.ID) == botAppID {
		return "bot:" + nonEmpty(s.Name, botAppID)
	}
	low := strings.ToLower(strings.TrimSpace(s.Name))
	for _, kw := range []string{"诊断助手"} {
		if strings.Contains(low, strings.ToLower(kw)) {
			return "bot:" + s.Name
		}
	}
	return ""
}

func extractRecentContextLines(feishuMsgs []feishuChatMessage, limit int) []string {
	if limit <= 0 {
		limit = 8
	}
	ordered := sortFeishuMessagesChronological(feishuMsgs)
	lines := make([]string, 0, len(ordered)*2)
	addMsg := func(m feishuChatMessage) {
		if m.Deleted {
			return
		}
		txt := strings.Join(strings.Fields(strings.TrimSpace(m.Content)), " ")
		if txt == "" {
			return
		}
		sender := nonEmpty(m.Sender.I18nNames["zh_cn"], nonEmpty(m.Sender.Name, m.Sender.ID))
		lines = append(lines, formatContextLine(m.CreateTime, sender, txt))
	}
	for _, m := range ordered {
		addMsg(m)
		for _, r := range sortFeishuMessagesChronological(m.ThreadReplies) {
			addMsg(r)
		}
	}
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	return lines
}

func formatContextLine(ts, sender, text string) string {
	sender = nonEmpty(sender, "成员")
	text = truncRunes(text, 220)
	if strings.TrimSpace(ts) != "" {
		return fmt.Sprintf("[%s] %s: %s", strings.TrimSpace(ts), sender, text)
	}
	return fmt.Sprintf("%s: %s", sender, text)
}

func buildMentionAssistantEvent(cfg extConfig, msg archiveMessage, res mentionDryRunResult, routingPrefs ...string) wire.AssistantEventParams {
	chatName := nonEmpty(res.DisplayChatName, nonEmpty(msg.ChatName, res.OpenChatID))
	senderName := nonEmpty(msg.SenderName, nonEmpty(msg.SenderID, "同事"))
	key := truncRunes("feishu-mention:"+res.OpenChatID+":"+res.OpenMsgID, 128)
	title := truncRunes("[群聊@我] "+chatName+" · "+senderName, 200)

	var b strings.Builder
	fmt.Fprintln(&b, cfg.skillHint())
	fmt.Fprintf(&b, "- chat_id: %s\n", res.OpenChatID)
	fmt.Fprintf(&b, "- chat_name: %s\n", chatName)
	fmt.Fprintf(&b, "- message_id: %s\n", res.OpenMsgID)
	if res.ThreadID != "" {
		fmt.Fprintf(&b, "- thread_id: %s\n", res.ThreadID)
	} else {
		b.WriteString("- thread_id: (无)\n")
	}
	fmt.Fprintf(&b, "- sender_name: %s\n", senderName)
	fmt.Fprintf(&b, "- bot_already_in_chat: %t\n", res.BotAlreadyInChat)
	writePlaybook(&b, cfg)
	fmt.Fprintf(&b, "\n### 消息正文\n%s\n", truncRunes(strings.TrimSpace(msg.Content), 1200))
	if len(res.AttachmentPaths) > 0 {
		fmt.Fprintf(&b, "\n%s\n", attachmentsSectionHeader)
		for _, p := range res.AttachmentPaths {
			if strings.TrimSpace(p) != "" {
				fmt.Fprintf(&b, "- %s\n", strings.TrimSpace(p))
			}
		}
	}
	if len(routingPrefs) > 0 {
		if sec := formatRoutingPreferencesSection(routingPrefs[0]); sec != "" {
			b.WriteString(sec)
		}
	}
	if len(res.ContextLines) > 0 {
		b.WriteString("\n### 近 8 条群聊上下文\n")
		for _, line := range res.ContextLines {
			fmt.Fprintf(&b, "- %s\n", line)
		}
	}

	actionHint := "Only for incidents: feishuoncall_invite_and_dispatch. Stop on duplicate or missing run_id. " + buildOncallJobActionHint(cfg)

	return wire.AssistantEventParams{
		Key:        key,
		Severity:   wire.AssistantEventSeverityInfo,
		Title:      title,
		Body:       truncRunes(b.String(), 3900),
		ActionHint: truncRunes(actionHint, 480),
		State:      wire.AssistantEventState("received"),
		Replace:    wire.AssistantEventReplaceFalse,
	}
}

func isRetryableAssistantEventErr(err error) bool {
	var e *ext.Error
	if errors.As(err, &e) {
		switch e.Code {
		case wire.AssistantErrorCodeAssistantOffline,
			wire.AssistantErrorCodeMachineOffline,
			wire.AssistantErrorCodeQueueFull,
			wire.AssistantErrorCodeRateLimited:
			return true
		}
	}
	return false
}

func normalizeName(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(s)), " "))
}

func senderMatches(s feishuSender, targetNorm string) bool {
	if targetNorm == "" {
		return false
	}
	if normalizeName(s.Name) == targetNorm {
		return true
	}
	for _, v := range s.I18nNames {
		if normalizeName(v) == targetNorm {
			return true
		}
	}
	return false
}

func mentionsOpenID(mentions []feishuMention, openID string) bool {
	if openID == "" {
		return false
	}
	for _, m := range mentions {
		if strings.TrimSpace(m.ID) == openID {
			return true
		}
	}
	return false
}

// --- Atomic MCP Write Tool: feishuoncall_invite_and_dispatch ---

type inviteAndDispatchReq struct {
	callerConversationID string
	CaseRef              string   `json:"case_ref,omitempty"`
	ForceNewCase         bool     `json:"force_new_case,omitempty"`
	ChatID               string   `json:"chat_id"`
	ChatName             string   `json:"chat_name,omitempty"`
	ThreadID             string   `json:"thread_id,omitempty"`
	MessageID            string   `json:"message_id,omitempty"`
	ParentID             string   `json:"parent_id,omitempty"`
	RootID               string   `json:"root_id,omitempty"`
	SenderName           string   `json:"sender_name,omitempty"`
	TriggerSenderID      string   `json:"trigger_sender_id,omitempty"`
	TriggerType          string   `json:"trigger_type,omitempty"`
	Text                 string   `json:"text"`
	Title                string   `json:"title,omitempty"`
	Severity             string   `json:"severity,omitempty"`
	RecentChatLines      []string `json:"recent_chat_lines,omitempty"`
	AttachmentPaths      []string `json:"attachment_paths,omitempty"`
	SkipPersonaEvent     *bool    `json:"skip_persona_event,omitempty"`
}

type inviteAndDispatchResult struct {
	OK                       bool         `json:"ok"`
	InvitedNow               bool         `json:"invited_now"`
	CaseID                   string       `json:"case_id"`
	CaseSeq                  int          `json:"case_seq"`
	ChatURL                  string       `json:"chat_url,omitempty"`
	RunID                    string       `json:"run_id,omitempty"`
	IsFollowup               bool         `json:"is_followup,omitempty"`
	PersonaTodoID            string       `json:"persona_todo_id,omitempty"`
	PersonaSessionID         string       `json:"persona_session_id,omitempty"`
	ExistingPersonaTodoID    string       `json:"existing_persona_todo_id,omitempty"`
	ExistingPersonaSessionID string       `json:"existing_persona_session_id,omitempty"`
	EvidencePlan             evidencePlan `json:"evidence_plan"`
	WorkerPlaybookPath       string       `json:"worker_playbook_path,omitempty"`
	ExecMode                 string       `json:"exec_mode,omitempty"`
	Deduped                  bool         `json:"deduped"`
}

func (a *extensionApp) executeInviteAndDispatch(ctx context.Context, req inviteAndDispatchReq) (*inviteAndDispatchResult, error) {
	req.ChatID = strings.TrimSpace(req.ChatID)
	req.ChatName = strings.TrimSpace(req.ChatName)
	req.Text = strings.TrimSpace(req.Text)
	if req.ChatID == "" || req.Text == "" {
		return nil, &ext.Error{Code: "invalid", Message: "chat_id and text are required"}
	}

	cfg := a.currentConfig()
	policy := a.currentPolicyLoader().Load()

	// 1. Secondary blacklist & whitelist validation on input chat_id & chat_name (blacklist always wins)
	if blocked, reason := policy.CheckChatBlocked("", req.ChatID, req.ChatName); blocked {
		return nil, &ext.Error{Code: "blocked", Message: "Invitation and dispatch denied by the blocklist: " + reason}
	}
	if allowed, reason := policy.CheckChatAllowed("", req.ChatID); !allowed {
		return nil, &ext.Error{Code: "blocked", Message: "Group is outside the allowlist: " + reason}
	}

	// 2. Check in-process bot & store health
	bot := a.currentBot()
	if bot == nil {
		return nil, &ext.Error{Code: "unavailable", Message: "Bot is not initialized"}
	}
	h := bot.Health()
	if h == nil || !h.OK {
		return nil, &ext.Error{Code: "unavailable", Message: "Check bot health and storage"}
	}

	// 3. Inspect target group via lark-cli --as user (external / member cap / bot presence / real name)
	feishu := a.currentFeishuBridge()
	insp, err := inspectGroupChatForBot(ctx, feishu, req.ChatID, cfg.AppID)
	if err != nil {
		return nil, &ext.Error{Code: "failed", Message: "Cannot verify the group. Check user permissions, group identity, visibility, member count and bot list."}
	}
	if blocked, reason := policy.CheckChatBlocked("", req.ChatID, req.ChatName, insp.ChatName, insp.ZhName, insp.EnName); blocked {
		return nil, &ext.Error{Code: "blocked", Message: "Verified group name is on the blocklist: " + reason}
	}
	if insp.IsExternal {
		return nil, &ext.Error{Code: "blocked", Message: "Cannot invite or dispatch to an external group"}
	}
	if cfg.MaxGroupMembers > 0 && insp.MemberCount > cfg.MaxGroupMembers {
		return nil, &ext.Error{
			Code:    "blocked",
			Message: fmt.Sprintf("Member count (%d) exceeds the limit (%d)", insp.MemberCount, cfg.MaxGroupMembers),
		}
	}

	if err := bot.verifyDispatch(ctx, oncallDispatchReq{ChatID: req.ChatID, CaseRef: req.CaseRef, ThreadID: req.ThreadID, MessageID: req.MessageID, ParentID: req.ParentID, RootID: req.RootID}); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	if err := checkVisible(req.Title, req.Text, req.SenderName); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	// 4. Invite bot if not yet in the chat, pre-suppressing duplicate bot_added auto-triage in-memory
	invitedNow := false
	if !insp.BotAlreadyInChat {
		bot.SuppressBotAddedForChat(req.ChatID, 120*time.Second)
		invited, _, invErr := feishu.InviteBotToChat(ctx, req.ChatID, cfg.AppID)
		if invErr != nil {
			return nil, &ext.Error{Code: "failed", Message: "Invitation failed. Check the group invitation permission."}
		}
		if !invited {
			return nil, &ext.Error{
				Code:    "failed",
				Message: "Invitation rejected. Check the configured bot ID.",
			}
		}
		invitedNow = true
		delay := a.inviteSettleDelay
		if delay <= 0 {
			delay = defaultInviteSettleDelay
		}
		select {
		case <-ctx.Done():
			return nil, &ext.Error{Code: "canceled", Message: ctx.Err().Error()}
		case <-time.After(delay):
		}
	}

	// 5. Best-effort fetch recent 20 chat lines if caller did not supply recent_chat_lines
	recentLines := req.RecentChatLines
	triggerSenderID := strings.TrimSpace(req.TriggerSenderID)
	var fetchedMsgs []feishuChatMessage
	if len(recentLines) == 0 || (triggerSenderID == "" && strings.TrimSpace(req.MessageID) != "") {
		if msgs, err := feishu.ListChatMessages(ctx, req.ChatID, 20); err == nil && len(msgs) > 0 {
			fetchedMsgs = msgs
			if len(recentLines) == 0 {
				recentLines = extractRecentContextLines(msgs, 20)
			}
		}
	}
	if triggerSenderID == "" && strings.TrimSpace(req.MessageID) != "" {
		wantMsgID := strings.TrimSpace(req.MessageID)
		for _, m := range fetchedMsgs {
			if strings.TrimSpace(m.MessageID) == wantMsgID && strings.HasPrefix(strings.TrimSpace(m.Sender.ID), "ou_") {
				triggerSenderID = strings.TrimSpace(m.Sender.ID)
				break
			}
			for _, r := range m.ThreadReplies {
				if strings.TrimSpace(r.MessageID) == wantMsgID && strings.HasPrefix(strings.TrimSpace(r.Sender.ID), "ou_") {
					triggerSenderID = strings.TrimSpace(r.Sender.ID)
					break
				}
			}
			if triggerSenderID != "" {
				break
			}
		}
	}

	// 6. Dispatch directly in-memory (defaults skip_persona_event=true to avoid ping-pong)
	skipEvent := true
	if req.SkipPersonaEvent != nil {
		skipEvent = *req.SkipPersonaEvent
	}
	chatName := nonEmpty(req.ChatName, nonEmpty(insp.ZhName, insp.ChatName))
	senderName := nonEmpty(req.SenderName, cfg.EffectiveSenderName())
	dispatchResp, err := bot.DispatchExternalTrigger(ctx, oncallDispatchReq{
		callerConversationID: req.callerConversationID,
		CaseRef:              strings.TrimSpace(req.CaseRef),
		ForceNewCase:         req.ForceNewCase,
		ChatID:               req.ChatID,
		ChatName:             chatName,
		ThreadID:             strings.TrimSpace(req.ThreadID),
		MessageID:            strings.TrimSpace(req.MessageID),
		ParentID:             strings.TrimSpace(req.ParentID),
		RootID:               strings.TrimSpace(req.RootID),
		SenderName:           senderName,
		TriggerSenderID:      triggerSenderID,
		TriggerType:          strings.TrimSpace(req.TriggerType),
		Text:                 req.Text,
		Title:                strings.TrimSpace(req.Title),
		Severity:             strings.TrimSpace(req.Severity),
		RecentChatLines:      recentLines,
		AttachmentPaths:      req.AttachmentPaths,
		SkipPersonaEvent:     &skipEvent,
	})
	if err != nil {
		return nil, &ext.Error{Code: "failed", Message: "派发诊断助手失败: " + err.Error()}
	}
	if !dispatchResp.OK || (!dispatchResp.Accepted && !dispatchResp.Deduped && dispatchResp.CaseID == "") {
		return nil, &ext.Error{Code: "failed", Message: nonEmpty(dispatchResp.Error, "诊断助手未接受派单")}
	}

	return &inviteAndDispatchResult{
		OK:                       true,
		InvitedNow:               invitedNow,
		CaseID:                   dispatchResp.CaseID,
		CaseSeq:                  dispatchResp.EffectiveSeq(),
		ChatURL:                  nonEmpty(dispatchResp.ChatURL, feishuChatApplink(req.ChatID)),
		RunID:                    dispatchResp.RunID,
		IsFollowup:               dispatchResp.IsFollowup,
		PersonaTodoID:            dispatchResp.PersonaTodoID,
		PersonaSessionID:         dispatchResp.PersonaSessionID,
		ExistingPersonaTodoID:    dispatchResp.PersonaTodoID,
		ExistingPersonaSessionID: dispatchResp.PersonaSessionID,
		EvidencePlan:             dispatchResp.EvidencePlan,
		WorkerPlaybookPath:       nonEmpty(dispatchResp.WorkerPlaybookPath, resolveWorkerPlaybookPath()),
		ExecMode:                 dispatchResp.ExecMode,
		Deduped:                  dispatchResp.Deduped,
	}, nil
}
