package node

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
	agytranscript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/agysubagent"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Antigravity (agy) transcript token accounting and model context window resolution (#12540).
// Native agy transcripts emit model, input_tokens (exclusive of cache_read_tokens), output_tokens,
// and cache_read_tokens on PLANNER_RESPONSE steps, and compact context on CHECKPOINT steps.

const agyMinCatalogWindow = 1024

// agyMetaCacheMax bounds agyMetas. Every list rebuild (once a second) looks up the metadata of every Antigravity row:
// the Desktop companion lists up to 256 conversations and the CLI companion up to 80, from two data directories,
// plus the parents of sub-agents. The cache must hold a whole rebuild's worth: an LRU swept in order by more keys
// than it holds misses on every lookup, and each miss reads and parses a whole transcript (a few hundred
// conversations kept a node at two cores). An entry is the transcript's summary, not its steps.
const agyMetaCacheMax = 1024

var agyModelWindowCache = struct {
	sync.Mutex
	byID map[string]int
}{byID: map[string]int{}}

type agyMetaEntry struct {
	file    os.FileInfo
	notices os.FileInfo
	steered os.FileInfo
	retries os.FileInfo
	path    string
	meta    agySessionMeta
	dirs    agyMetaDirs
}

// agyMetaDirs records the data root and every directory below it down to the export's parent.
type agyMetaDirs [5]os.FileInfo

func (d agyMetaDirs) matches(previous agyMetaDirs) bool {
	for i, info := range d {
		old := previous[i]
		if info == nil || old == nil || !os.SameFile(info, old) || info.Mode() != old.Mode() ||
			!fileChangeTime(info).Equal(fileChangeTime(old)) {
			return false
		}
	}
	return true
}

func (e *agyMetaEntry) reusable(path string, info os.FileInfo, now time.Time) bool {
	return e != nil && info != nil && e.path == path && sameAgyFile(info, e.file) && now.Sub(info.ModTime()) > time.Second &&
		(e.meta.background.nextExpiry.IsZero() || now.Before(e.meta.background.nextExpiry))
}

type agyMetaFiles struct {
	dirs                agyMetaDirs
	file                os.FileInfo
	notices             os.FileInfo
	steered             os.FileInfo
	retries             os.FileInfo
	path                string
	conversationMissing bool
}

func (f agyMetaFiles) matches(path string, info os.FileInfo) bool {
	return f.file != nil && f.path == path && sameAgyFile(f.file, info)
}

// probeAgyMetaFiles can only revalidate metadata from a successful rooted read. Symlinks below the data root,
// changed directory identities or permissions, and ambiguous lookups all go back through agyBrain.
func probeAgyMetaFiles(dir, conversation, preferred string) agyMetaFiles {
	// The fast path needs directory change times to detect changes to access (including ACLs).
	if (runtime.GOOS != "darwin" && runtime.GOOS != "linux") || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir ||
		(preferred != agyTranscriptPath && preferred != agyFullTranscriptPath) {
		return agyMetaFiles{}
	}
	var files agyMetaFiles
	info, err := os.Stat(dir) // agyBrain accepts a linked data root.
	if err != nil || !info.IsDir() || fileChangeTime(info).IsZero() {
		return agyMetaFiles{}
	}
	files.dirs[0] = info
	parent := dir
	for i, component := range [...]string{"brain", conversation, ".system_generated", "logs"} {
		parent = filepath.Join(parent, component)
		info, err := os.Lstat(parent)
		if i < 2 && errors.Is(err, os.ErrNotExist) { // missing brain or conversation directory
			return agyMetaFiles{conversationMissing: true}
		}
		if err != nil || !info.IsDir() || fileChangeTime(info).IsZero() {
			return agyMetaFiles{}
		}
		files.dirs[i+1] = info
	}
	files.path = preferred
	info, err = os.Lstat(filepath.Join(parent, filepath.Base(files.path)))
	if errors.Is(err, os.ErrNotExist) {
		files.path = agyOtherTranscriptPath(preferred)
		info, err = os.Lstat(filepath.Join(parent, filepath.Base(files.path)))
	}
	if err != nil || !info.Mode().IsRegular() {
		return agyMetaFiles{}
	}
	files.file = info
	if notices, err := os.Lstat(filepath.Join(dir, "brain", conversation, promptnotice.FileName)); err == nil && notices.Mode().IsRegular() {
		files.notices = notices
	}
	if steered, err := os.Lstat(filepath.Join(dir, "brain", conversation, agyinput.SteeredFileName)); err == nil && steered.Mode().IsRegular() {
		files.steered = steered
	}
	if retries, err := os.Lstat(filepath.Join(dir, "brain", conversation, agyinput.RetryFileName)); err == nil && retries.Mode().IsRegular() {
		files.retries = retries
	}
	return files
}

func agyOtherTranscriptPath(path string) string {
	if path == agyFullTranscriptPath {
		return agyTranscriptPath
	}
	return agyFullTranscriptPath
}

type agySessionMeta struct {
	agyTranscriptUsage
	background   agyBackgroundTasks
	subagents    []proto.Subagent
	completeRead bool
}

type agyMetaResult struct {
	meta     agySessionMeta
	readable bool
}

func firstPositive64(vals ...int64) int64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func firstPositiveInt(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func clampInt64ToInt(v int64) int {
	if v <= 0 {
		return 0
	}
	if v > math.MaxInt {
		return math.MaxInt
	}
	return int(v)
}

func addSaturatingInt(a int, b int64) int {
	if b <= 0 {
		return a
	}
	if b > math.MaxInt-int64(a) {
		return math.MaxInt
	}
	return a + int(b)
}

// extractAgyUsage forwards the pure token/usage summary to the execution domain.
func extractAgyUsage(steps []agyStep) agyTranscriptUsage {
	return agytranscript.ExtractUsage(steps)
}

// parseAgyModelWindow parses an optional context window token count from an extra column of `agy models`
// (such as "1000000", "200k", "1m", or "context_window=1000000"). Arbitrary text returns 0.
func parseAgyModelWindow(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	lower := strings.ToLower(s)
	for _, prefix := range []string{"context_window=", "context_window:", "context=", "context:", "window=", "window:", "ctx=", "ctx:"} {
		if after, ok := strings.CutPrefix(lower, prefix); ok {
			lower = strings.TrimSpace(after)
			break
		}
	}
	lower = strings.TrimSuffix(lower, "tokens")
	lower = strings.TrimSpace(lower)
	lower = strings.ReplaceAll(lower, ",", "")
	lower = strings.ReplaceAll(lower, "_", "")
	if lower == "" {
		return 0
	}
	mult := 1
	switch lower[len(lower)-1] {
	case 'k':
		mult = 1_000
		lower = lower[:len(lower)-1]
	case 'm':
		mult = 1_000_000
		lower = lower[:len(lower)-1]
	}
	if lower == "" {
		return 0
	}
	for _, r := range lower {
		if r < '0' || r > '9' {
			return 0
		}
	}
	n, err := strconv.Atoi(lower)
	if err != nil || n <= 0 || n > math.MaxInt/mult {
		return 0
	}
	w := n * mult
	if w < agyMinCatalogWindow {
		return 0
	}
	return w
}

func recordAgyModelWindows(windows map[string]int) {
	if len(windows) == 0 {
		return
	}
	agyModelWindowCache.Lock()
	defer agyModelWindowCache.Unlock()
	for id, w := range windows {
		key := strings.ToLower(strings.TrimSpace(id))
		if key != "" && w > 0 {
			agyModelWindowCache.byID[key] = w
		}
	}
}

func lookupAgyModelWindow(model string) int {
	agyModelWindowCache.Lock()
	defer agyModelWindowCache.Unlock()
	return lookupAgyWindowMap(agyModelWindowCache.byID, model)
}

func lookupAgyWindowMap(windows map[string]int, model string) int {
	if len(windows) == 0 {
		return 0
	}
	candidates := agyModelCandidates(model)
	for _, c := range candidates {
		key := strings.ToLower(proto.TrimModelWindow(strings.TrimSpace(c)))
		if key == "" || isBracketedModel(key) {
			continue
		}
		if w := windows[key]; w > 0 {
			return w
		}
		for i := 0; i < len(key); i++ {
			if key[i] == '/' && i+1 < len(key) {
				if w := windows[key[i+1:]]; w > 0 {
					return w
				}
			}
		}
	}
	return 0
}

func agyModelCandidates(models ...string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(m string) {
		m = strings.TrimSpace(m)
		if m == "" || seen[m] {
			return
		}
		seen[m] = true
		out = append(out, m)
	}
	for _, m := range models {
		add(m)
		if stripped, _, ok := proto.SplitModelEffortSuffix(proto.TrimModelWindow(m)); ok {
			add(stripped)
		}
	}
	return out
}

// agyContextWindow resolves the context window for an Antigravity session without fabricating numbers for unknown
// models: a transcript-recorded window comes first, then a managed launcher's MaxContext / Models catalog (matching
// both exact and effort-stripped IDs), then discovered agyModelList window metadata, then built-in known model rules
// for the model that answered, else 0.
func agyContextWindow(l *proto.ManagedLauncher, model string, recorded, used int, catalogLookup func(string) int, fallbackModels ...string) int {
	if recorded > 0 {
		return recorded
	}
	allModels := make([]string, 0, 1+len(fallbackModels))
	if strings.TrimSpace(model) != "" {
		allModels = append(allModels, model)
	}
	allModels = append(allModels, fallbackModels...)
	candidates := agyModelCandidates(allModels...)
	if l != nil {
		if w := launcherContextWindow(*l, used, candidates...); w > 0 {
			return w
		}
	}
	if catalogLookup != nil {
		for _, c := range candidates {
			if w := catalogLookup(c); w > 0 {
				return w
			}
		}
	}
	for _, m := range allModels {
		if w := contextWindowOf(m, 0, used); w > 0 {
			return w
		}
	}
	return 0
}

func (n *Node) agyContextWindowFor(s *proto.Session, transcriptModel string, recorded, used int) int {
	if recorded > 0 {
		return recorded
	}
	var lPtr *proto.ManagedLauncher
	var fallbacks []string
	if s != nil {
		if l, ok := n.sessionManagedLauncher(s.SessionID, s.Launcher); ok {
			lPtr = &l
		}
		if s.Model != "" && s.Model != transcriptModel {
			fallbacks = append(fallbacks, s.Model)
		}
		var requested string
		if s.RequestedModel != nil && *s.RequestedModel != "" {
			requested = *s.RequestedModel
		} else if n != nil && n.state != nil && s.SessionID != "" {
			if st, ok := n.state.get(s.SessionID); ok && st.Model != "" {
				requested = st.Model
			}
		}
		if requested != "" && requested != transcriptModel && requested != s.Model {
			fallbacks = append(fallbacks, requested)
		}
	}
	return agyContextWindow(lPtr, transcriptModel, recorded, used, lookupAgyModelWindow, fallbacks...)
}

// resolveAgyContextWindow fills missing context metadata for a companion-supplied row.
func (n *Node) resolveAgyContextWindow(s *proto.Session) {
	n.resolveAgyContextWindowIn(s, nil)
}

func (n *Node) resolveAgyContextWindowIn(s *proto.Session, pass *codexListPass) {
	if s == nil {
		return
	}
	var conversation string
	if s.SourceInstanceID != agyRemoteRuntimeID {
		conversation, _, _ = agyswarm.ExtractConversationID(s.SessionID, s.SourceInstanceID)
	}
	n.resolveAgyContextIn(s, conversation, pass)
}

func (n *Node) resolveAgyContext(s *proto.Session, conversation string) {
	n.resolveAgyContextIn(s, conversation, nil)
}

func (n *Node) resolveAgyContextIn(s *proto.Session, conversation string, pass *codexListPass) {
	if s.ContextTokens > 0 && s.ContextWindow <= 0 {
		s.ContextWindow = proto.Tokens32(n.agyContextWindowFor(s, s.Model, 0, int(s.ContextTokens)))
	}
	if s.UpdatedAt.IsZero() && conversation != "" {
		if u, ok := n.agyTranscriptMetaForList(conversation, pass); ok && !u.ModTime().IsZero() {
			s.UpdatedAt = u.ModTime()
		}
	}
	if bd := s.ContextBreakdown(); bd != nil && (bd.Source == proto.ContextBreakdownExact || s.ContextTokens > 0) {
		fillBreakdownDerived(s, bd, 0)
		return
	}
	s.SetContextBreakdown(nil)
	if s.ContextTokens <= 0 {
		return
	}
	// The companion may have filtered out a rewound tail that is still on disk. Pair the
	// local category weights with companion counts only when their observed usage agrees.
	if u, ok := n.agyTranscriptMetaForList(conversation, pass); ok && proto.Tokens32(u.ContextTokens()) == s.ContextTokens &&
		(s.OutputTokensValue() == 0 || int32(u.OutputTokens()) == s.OutputTokensValue()) {
		setAgyContextBreakdown(s, u.ContextStats())
	}
}

func setAgyContextBreakdown(s *proto.Session, stats transcript.ContextStats) {
	if bd := s.ContextBreakdown(); bd != nil && bd.Source == proto.ContextBreakdownExact {
		fillBreakdownDerived(s, bd, 0)
		return
	}
	if s.ContextTokens <= 0 || stats.Empty() {
		s.SetContextBreakdown(nil)
		return
	}
	// Native exports can omit model instructions and clip message/tool bodies even from step zero.
	// Scale the observed categories without assigning the unrecorded context to system and rules.
	const fullWindow = false
	s.SetContextBreakdown(transcript.BuildContextBreakdown(stats, int(s.ContextTokens), int(s.ContextWindow), 0, fullWindow))
}

// agyTranscriptMeta reads the cached token usage, background work and latest turn of an agy conversation on disk.
func (n *Node) agyTranscriptMeta(conversation string) (agySessionMeta, bool) {
	return n.agyTranscriptMetaAt(conversation, time.Now().UTC())
}

// agyTranscriptMetaForList shares the CLI root selection and compact-first lookup among the readers of a list row.
func (n *Node) agyTranscriptMetaForList(conversation string, pass *codexListPass) (agySessionMeta, bool) {
	return pass.agyMetaOf(conversation, n.agyTranscriptMeta)
}

func (p *codexListPass) agyMetaOf(conversation string, read func(string) (agySessionMeta, bool)) (agySessionMeta, bool) {
	if p == nil || conversation == "" {
		return read(conversation)
	}
	if result, ok := p.agyMetas[conversation]; ok {
		return result.meta, result.readable
	}
	meta, readable := read(conversation)
	p.rememberAgyMeta(conversation, meta, readable)
	return meta, readable
}

func (p *codexListPass) rememberAgyMeta(conversation string, meta agySessionMeta, readable bool) {
	if p == nil {
		return
	}
	if p.agyMetas == nil {
		p.agyMetas = make(map[string]agyMetaResult)
	}
	p.agyMetas[conversation] = agyMetaResult{meta: meta, readable: readable}
}

func (n *Node) agyTranscriptMetaAt(conversation string, now time.Time) (agySessionMeta, bool) {
	if n == nil || conversation == "" || !uuidRe.MatchString(conversation) {
		return agySessionMeta{}, false
	}
	return n.agyTranscriptMetaIn(n.agyRootKnownFor(conversation), conversation, now, agyTranscriptPath)
}

func (n *Node) agyDesktopTranscriptMeta(conversation string) (agySessionMeta, bool) {
	if n == nil || conversation == "" || !uuidRe.MatchString(conversation) {
		return agySessionMeta{}, false
	}
	now := time.Now().UTC()
	for _, root := range n.agyDesktopDataRoots() {
		if meta, ok := n.agyTranscriptMetaIn(root, conversation, now, agyTranscriptPath); ok {
			return meta, true
		}
	}
	return agySessionMeta{}, false
}

func agyMetaKey(dir, conversation, rel string) string {
	base := filepath.Join(dir, conversation)
	if rel == agyFullTranscriptPath {
		return filepath.Join(base, rel)
	}
	return base
}

func (n *Node) agyTranscriptMetaIn(dir, conversation string, now time.Time, rel string) (agySessionMeta, bool) {
	if n == nil || dir == "" || conversation == "" || !uuidRe.MatchString(conversation) {
		return agySessionMeta{}, false
	}
	key := agyMetaKey(dir, conversation, rel)
	cached := n.cachedAgyMeta(key)
	files := probeAgyMetaFiles(dir, conversation, rel)
	if files.conversationMissing {
		n.forgetMissingAgyMeta(key, cached, os.ErrNotExist)
		return agySessionMeta{}, false
	}
	if cached.reusable(files.path, files.file, now) && files.dirs.matches(cached.dirs) && sameAgyExport(cached.notices, files.notices) && sameAgyExport(cached.steered, files.steered) && sameAgyExport(cached.retries, files.retries) {
		return cached.meta, true
	}
	return n.readAgyTranscriptMeta(dir, conversation, now, rel, key, cached, files)
}

func (n *Node) cachedAgyMeta(key string) *agyMetaEntry {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyMetas == nil {
		return nil
	}
	cached, _ := n.agyMetas.get(key)
	return cached
}

func (n *Node) forgetMissingAgyMeta(key string, cached *agyMetaEntry, err error) {
	if cached == nil || !errors.Is(err, os.ErrNotExist) {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if current, _ := n.agyMetas.peek(key); current == cached {
		n.agyMetas.delete(key)
	}
}

func (n *Node) agyVerifiedSnapshot(snapKey, rel string) *agyParsed {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agySnapshots == nil {
		return nil
	}
	if snap, _ := n.agySnapshots.peek(snapKey); snap != nil && snap.files != nil {
		if p := snap.primary; snap.files.source == rel && p != nil && !p.unverifiedAppend {
			return p
		}
		if p := snap.full; rel == agyFullTranscriptPath && p != nil && !p.unverifiedAppend {
			return p
		}
	}
	return nil
}

func (n *Node) readAgyTranscriptMeta(dir, conversation string, now time.Time, rel, key string, cached *agyMetaEntry, files agyMetaFiles) (agySessionMeta, bool) {
	root, err := agyBrain(dir, conversation)
	if err != nil {
		n.forgetMissingAgyMeta(key, cached, err)
		return agySessionMeta{}, false
	}
	defer root.Close()
	noticesFile, steeredFile, retriesFile := promptnotice.Stat(root), agyinput.StatSteered(root), agyinput.StatRetries(root)
	info, err := root.Stat(rel)
	if errors.Is(err, os.ErrNotExist) {
		rel = agyOtherTranscriptPath(rel)
		info, err = root.Stat(rel)
	}
	if err != nil || !info.Mode().IsRegular() {
		n.forgetMissingAgyMeta(key, cached, err)
		return agySessionMeta{}, false
	}
	var dirs agyMetaDirs
	if files.matches(rel, info) {
		dirs = files.dirs
	}
	if cached.reusable(rel, info, now) && sameAgyExport(cached.notices, noticesFile) && sameAgyExport(cached.steered, steeredFile) &&
		sameAgyExport(cached.retries, retriesFile) {
		if dirs[0] != nil {
			n.storeAgyMeta(key, &agyMetaEntry{file: info, notices: noticesFile, steered: steeredFile, retries: retriesFile, path: rel, meta: cached.meta, dirs: dirs})
		}
		return cached.meta, true
	}

	var steps []agyStep
	var completeRead bool
	if parsed := n.agyVerifiedSnapshot(filepath.Join(dir, conversation), rel); parsed != nil && agyExportReusable(info, now) && sameAgyExport(info, parsed.file) {
		steps, completeRead = parsed.fold.Steps(), parsed.length > 0 && int64(parsed.length) == info.Size()
	} else {
		raw, err := root.ReadFile(rel)
		if err != nil {
			return agySessionMeta{}, false
		}
		end := bytes.LastIndexByte(raw, '\n') + 1
		completeRead = end > 0 && end == len(raw) && int64(end) == info.Size()
		if parsed != nil && parsed.length == end && sha256.Sum256(raw[:end]) == parsed.digestSum {
			steps = parsed.fold.Steps()
		} else {
			steps = parseAgyStepsMeta(raw[:end], conversation)
		}
	}
	steps = withAgyPromptNotices(root, agyPrepareInputs(steps, agyinput.ReadSteered(root), agyinput.ReadRetries(root)))
	usage := extractAgyUsage(steps)
	usage.SetTurn(summarizeAgyTurn(steps))
	usage.SetModTime(info.ModTime().UTC())
	usage.SetSize(info.Size())
	subs := agysubagent.Extract(conversation, agySubagentSteps(steps), agysubagent.ExternalReader(root), now).Subagents()
	meta := agySessionMeta{agyTranscriptUsage: usage, background: agyBackgroundAt(steps, conversation, dir, root, now), subagents: subs, completeRead: completeRead}
	meta.ownStrings()
	n.storeAgyMeta(key, &agyMetaEntry{file: info, notices: noticesFile, steered: steeredFile, retries: retriesFile, path: rel, meta: meta, dirs: dirs})
	return meta, true
}

func (n *Node) storeAgyMeta(key string, entry *agyMetaEntry) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyMetas == nil {
		n.agyMetas = newLRU[string, *agyMetaEntry](agyMetaCacheMax)
	}
	n.agyMetas.put(key, entry)
}

// ownStrings copies the text the cache keeps out of the parsed steps, so a cached entry holds its own few bytes
// rather than a whole step's content.
func (m *agySessionMeta) ownStrings() {
	m.SetFirst(strings.Clone(m.First()))
	m.SetSystemPrompt(strings.Clone(m.SystemPrompt()))
	turn := m.Turn()
	turn.SetLastText(strings.Clone(turn.LastText()))
	turn.SetActivity(strings.Clone(turn.Activity()))
	turn.SetActivityWords(strings.Clone(turn.ActivityWords()))
	turn.SetTurnError(strings.Clone(turn.TurnError()))
	m.SetTurn(turn)
}

// mergeAgyTranscript populates a standalone agy pane row from its local transcript.
func (n *Node) mergeAgyTranscript(s *proto.Session, conversation string) {
	n.mergeAgyTranscriptIn(s, conversation, nil)
}

func (n *Node) mergeAgyTranscriptIn(s *proto.Session, conversation string, pass *codexListPass) {
	if s == nil {
		return
	}
	if u, ok := n.agyTranscriptMetaForList(conversation, pass); ok {
		u.background.apply(s)
		n.applyAgyActivity(s, u.Turn()) // the newest landed step, as a transcript row's activity (#26900)
		if s.Model == "" && u.Model() != "" {
			s.Model = u.Model()
		}
		if u.OutputTokens() > 0 {
			s.SetOutputTokens(int(u.OutputTokens()))
		}
		if s.UpdatedAt.IsZero() && !u.ModTime().IsZero() {
			s.UpdatedAt = u.ModTime()
		}
		if s.Rev == 0 && u.Size() > 0 {
			s.Rev = u.Size()
		}
		if s.Plan == nil && u.Plan() != nil {
			s.Plan = u.Plan().Clone()
		}
		n.setAgyTranscriptContext(s, u.agyTranscriptUsage)
		return
	}
	n.resolveAgyContext(s, "")
}

func (n *Node) setAgyTranscriptContext(s *proto.Session, u agyTranscriptUsage) {
	switch {
	case u.ContextTokens() > 0:
		s.ContextTokens = proto.Tokens32(u.ContextTokens())
		recorded := firstPositiveInt(u.ContextWindow(), int(s.ContextWindow))
		model := firstNonEmpty(u.Model(), s.Model)
		s.ContextWindow = proto.Tokens32(n.agyContextWindowFor(s, model, recorded, u.ContextTokens()))
	case u.Compacted():
		s.ContextTokens, s.ContextWindow = 0, 0
	default:
		n.resolveAgyContext(s, "")
		return
	}
	setAgyContextBreakdown(s, u.ContextStats())
}
