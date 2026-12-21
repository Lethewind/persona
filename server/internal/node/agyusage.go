package node

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
	agytranscript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/agysubagent"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Antigravity (agy) transcript token accounting and model context window resolution (#12540).
// Native agy transcripts emit model, input_tokens (exclusive of cache_read_tokens), output_tokens,
// and cache_read_tokens on PLANNER_RESPONSE steps, and compact context on CHECKPOINT steps.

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

type (
	agyMetaDirs  = transcriptindex.AgyMetaDirs
	agyMetaFiles = transcriptindex.AgyMetaFiles
)

func (e *agyMetaEntry) reusable(path string, info os.FileInfo, now time.Time) bool {
	return e != nil && info != nil && e.path == path && sameAgyFile(info, e.file) && now.Sub(info.ModTime()) > time.Second &&
		(e.meta.background.NextExpiry().IsZero() || now.Before(e.meta.background.NextExpiry()))
}

func probeAgyMetaFiles(dir, conversation, preferred string) agyMetaFiles {
	return transcriptindex.ProbeAgyMetaFiles(dir, conversation, preferred, agyTranscriptPath, agyFullTranscriptPath, fileChangeTime)
}

func agyOtherTranscriptPath(path string) string {
	return transcriptindex.AgyOtherTranscriptPath(path, agyTranscriptPath, agyFullTranscriptPath)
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

func firstPositiveInt(vals ...int) int { return transcriptindex.FirstPositiveInt(vals...) }

// extractAgyUsage forwards the pure token/usage summary to the execution domain.
func extractAgyUsage(steps []agyStep) agyTranscriptUsage { return agytranscript.ExtractUsage(steps) }

func parseAgyModelWindow(raw string) int { return transcriptindex.ParseAgyModelWindow(raw) }

func recordAgyModelWindows(windows map[string]int) {
	if len(windows) == 0 {
		return
	}
	agyModelWindowCache.Lock()
	transcriptindex.MergeAgyModelWindows(agyModelWindowCache.byID, windows)
	agyModelWindowCache.Unlock()
}

func lookupAgyModelWindow(model string) int {
	agyModelWindowCache.Lock()
	defer agyModelWindowCache.Unlock()
	return lookupAgyWindowMap(agyModelWindowCache.byID, model)
}

func lookupAgyWindowMap(windows map[string]int, model string) int {
	return transcriptindex.LookupAgyWindowMap(windows, model, isBracketedModel)
}

func agyModelCandidates(models ...string) []string {
	return transcriptindex.AgyModelCandidates(models...)
}

func agyContextWindow(l *proto.ManagedLauncher, model string, recorded, used int, catalogLookup func(string) int, fallbackModels ...string) int {
	return transcriptindex.AgyContextWindow(l, model, recorded, used, launcherContextWindow, catalogLookup, contextWindowOf, fallbackModels...)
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
		var requested string
		if s.RequestedModel != nil && *s.RequestedModel != "" {
			requested = *s.RequestedModel
		} else if n != nil && n.state != nil && s.SessionID != "" {
			if st, ok := n.state.get(s.SessionID); ok {
				requested = st.Model
			}
		}
		fallbacks = transcriptindex.AgyFallbackModels(s.Model, transcriptModel, requested)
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
	transcriptindex.SetAgyContextBreakdown(s, stats, func(row *proto.Session, bd *proto.ContextBreakdown) { fillBreakdownDerived(row, bd, 0) })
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
	return transcriptindex.AgyMetaKey(dir, conversation, rel, agyFullTranscriptPath)
}

func (n *Node) agyTranscriptMetaIn(dir, conversation string, now time.Time, rel string) (agySessionMeta, bool) {
	if n == nil || dir == "" || conversation == "" || !uuidRe.MatchString(conversation) {
		return agySessionMeta{}, false
	}
	key := agyMetaKey(dir, conversation, rel)
	cached := n.cachedAgyMeta(key)
	files := probeAgyMetaFiles(dir, conversation, rel)
	if files.ConversationMissing() {
		n.forgetMissingAgyMeta(key, cached, os.ErrNotExist)
		return agySessionMeta{}, false
	}
	if cached.reusable(files.Path(), files.File(), now) && files.Dirs().Matches(cached.dirs, fileChangeTime) && sameAgyExport(cached.notices, files.Notices()) && sameAgyExport(cached.steered, files.Steered()) && sameAgyExport(cached.retries, files.Retries()) {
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
		if p := snap.primary; snap.files.Source() == rel && p != nil && !p.UnverifiedAppend() {
			return p
		}
		if p := snap.full; rel == agyFullTranscriptPath && p != nil && !p.UnverifiedAppend() {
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
	if files.Matches(rel, info, sameAgyFile) {
		dirs = files.Dirs()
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
	if parsed := n.agyVerifiedSnapshot(filepath.Join(dir, conversation), rel); parsed != nil && agyExportReusable(info, now) && sameAgyExport(info, parsed.File()) {
		steps, completeRead = parsed.Fold().Steps(), parsed.Length() > 0 && int64(parsed.Length()) == info.Size()
	} else {
		raw, err := root.ReadFile(rel)
		if err != nil {
			return agySessionMeta{}, false
		}
		end := bytes.LastIndexByte(raw, '\n') + 1
		completeRead = end > 0 && end == len(raw) && int64(end) == info.Size()
		if parsed != nil && parsed.Length() == end && sha256.Sum256(raw[:end]) == parsed.DigestSum() {
			steps = parsed.Fold().Steps()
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

func (m *agySessionMeta) ownStrings() { transcriptindex.OwnAgyUsageStrings(&m.agyTranscriptUsage) }

// mergeAgyTranscript populates a standalone agy pane row from its local transcript.
func (n *Node) mergeAgyTranscript(s *proto.Session, conversation string) {
	n.mergeAgyTranscriptIn(s, conversation, nil)
}

func (n *Node) mergeAgyTranscriptIn(s *proto.Session, conversation string, pass *codexListPass) {
	if s == nil {
		return
	}
	if u, ok := n.agyTranscriptMetaForList(conversation, pass); ok {
		u.background.Apply(s)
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
