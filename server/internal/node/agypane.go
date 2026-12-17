package node

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agysubagent"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/node/vizguard"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

type agyPaneBinding struct {
	conversation string
	verified     bool
	// verifiedFor caches the exact (herdr, hook) reporter pair that already resolved
	// definitively to this verified binding, avoiding repeated disk probes while subagents run (#32816).
	verifiedFor panebind.RawReports
}

func (b agyPaneBinding) toBind() panebind.Binding {
	return panebind.NewBinding(b.conversation, b.verified, b.verifiedFor)
}

func agyBindingFrom(b panebind.Binding) agyPaneBinding {
	return agyPaneBinding{conversation: b.Conversation(), verified: b.Verified(), verifiedFor: b.VerifiedFor()}
}

type agyParentSubagentInfo struct {
	file      os.FileInfo
	path      string
	hasInvoke bool
	children  map[string]bool
}

var agyEmbeddedUUIDRe = lazyre.New(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)

func (n *Node) agyBindEnv(rootFor func(string) string) panebind.Env {
	return panebind.NewEnv(
		rootFor,
		func(dir, parent string) (bool, map[string]bool) {
			info := n.agyParentSubagents(dir, parent)
			return info.hasInvoke, info.children
		},
		agyBrain,
	)
}

// reportedAgyConversation is the conversation herdr's antigravity-cli integration reports for a pane's row. Persona's own
// hooks report too (agyhooks.go): agyReportedLocked is the two together.
func reportedAgyConversation(a host.Agent) string {
	s := a.AgentSession
	if a.Agent == agyAgent && s != nil && (s.Source == "herdr:antigravity_cli" || s.Source == agyPresenceSource) &&
		s.Agent == agyAgent && s.Kind == "id" && uuidRe.MatchString(s.Value) {
		return s.Value
	}
	return ""
}

// agyIsClearedLocked reports whether conversation has been excluded on pane by session.clear.
func (n *Node) agyIsClearedLocked(pane, conversation string) bool {
	return conversation != "" && n.agyCleared[pane][conversation]
}

// addAgyClearedLocked records conversation as excluded on pane after session.clear.
func (n *Node) addAgyClearedLocked(pane, conversation string) {
	if pane == "" || conversation == "" {
		return
	}
	if n.agyCleared == nil {
		n.agyCleared = map[string]map[string]bool{}
	}
	set := n.agyCleared[pane]
	if set == nil {
		set = map[string]bool{}
		n.agyCleared[pane] = set
	}
	set[conversation] = true
}

// removeAgyClearedLocked removes conversation from pane's excluded set.
func (n *Node) removeAgyClearedLocked(pane, conversation string) {
	set := n.agyCleared[pane]
	if len(set) == 0 || conversation == "" {
		return
	}
	delete(set, conversation)
	if len(set) == 0 {
		delete(n.agyCleared, pane)
	}
}

// agyClearedCopyLocked returns a snapshot of pane's excluded conversations for lock-free disk probes.
func (n *Node) agyClearedCopyLocked(pane string) map[string]bool {
	set := n.agyCleared[pane]
	if len(set) == 0 {
		return nil
	}
	cp := make(map[string]bool, len(set))
	for k := range set {
		cp[k] = true
	}
	return cp
}

// agyIsSubagentOfCleared reports whether candidate is a subagent of any cleared parent conversation.
// Callers must NOT hold n.mu (may probe transcripts on disk).
func (n *Node) agyIsSubagentOfCleared(candidate string, cleared map[string]bool) bool {
	return n.agyBindEnv(n.agyRootFor).IsSubagentOfCleared(candidate, cleared)
}

// agyHerdrReportedLocked returns the host-reported Antigravity conversation for a, suppressing any
// previous conversation excluded by session.clear (n.agyCleared).
func (n *Node) agyHerdrReportedLocked(a host.Agent) string {
	conv := reportedAgyConversation(a)
	if n.agyIsClearedLocked(a.PaneID, conv) {
		return ""
	}
	return conv
}

// agyHookReportedLocked returns the hook-reported Antigravity conversation for pane, suppressing any
// previous conversation excluded by session.clear (n.agyCleared).
func (n *Node) agyHookReportedLocked(pane string) string {
	conv := n.agyReports[pane].conversation
	if n.agyIsClearedLocked(pane, conv) {
		return ""
	}
	return conv
}

// agyPaneHasRawLocked reports whether any unfiltered host snapshot (including pre-enrichment host reports)
// or hook report for pane still carries conversation.
func (n *Node) agyPaneHasRawLocked(pane, conversation string) bool {
	if conversation == "" {
		return false
	}
	if n.agyReports[pane].conversation == conversation {
		return true
	}
	for _, byPane := range n.hostAgyRaw {
		if byPane[pane] == conversation {
			return true
		}
	}
	for _, agents := range n.hostAgents {
		for _, raw := range agents {
			if raw.PaneID == pane && reportedAgyConversation(raw) == conversation {
				return true
			}
		}
	}
	return false
}

// agyReportedLocked is the conversation the pane's agy row has been reported in, by herdr's integration or by
// Persona's own hook (agyhooks.go). The two must agree: when both speak and differ, nothing is known.
func (n *Node) agyReportedLocked(a host.Agent) string {
	if a.Agent != agyAgent {
		return ""
	}
	herdr := n.agyHerdrReportedLocked(a)
	hook := n.agyHookReportedLocked(a.PaneID)
	if herdr != "" && hook != "" && herdr != hook {
		return ""
	}
	return cmp.Or(herdr, hook)
}

// agyReported is agyReportedLocked for a caller that does not hold n.mu.
func (n *Node) agyReported(a host.Agent) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.agyReportedLocked(a)
}

// rawAgyConversationLocked checks the latest raw snapshots of every engine as well as the pane row.
// The row ID is pane-derived. Cwd and previously bound session IDs cannot identify
// a native conversation, and ambiguous reports do not authorize a read or resume.
func (n *Node) rawAgyConversationLocked(id, pane string) string {
	a := n.agents[id]
	conversation := n.agyReportedLocked(a)
	if conversation == "" || a.PaneID != pane || id != otherSession(a) {
		return ""
	}
	matches := 0
	for _, agents := range n.hostAgents {
		for _, raw := range agents {
			reported := n.agyReportedLocked(raw)
			if raw.PaneID == pane {
				if reported != conversation {
					return ""
				}
				matches++
			} else if n.agyPaneClaimsLocked(raw, conversation) {
				return ""
			}
		}
	}
	if matches != 1 {
		return ""
	}
	return conversation
}

// rawAgyReportsLocked returns the uncontested per-pane (herdr, hook) report pair for id/pane.
// Unlike rawAgyConversationLocked, it preserves a pair where herdr and hook report different
// UUIDs so agyConversation can reconcile parent and built-in subagent reports off-lock (#32816),
// while still rejecting missing rows, duplicate pane entries, and cross-pane contention.
func (n *Node) rawAgyReportsLocked(id, pane string) (panebind.RawReports, bool) {
	a := n.agents[id]
	if a.Agent != agyAgent || a.PaneID != pane || id != otherSession(a) {
		return panebind.RawReports{}, false
	}
	rep := panebind.NewRawReports(n.agyHerdrReportedLocked(a), n.agyHookReportedLocked(a.PaneID))
	if rep.Herdr() == "" && rep.Hook() == "" {
		return panebind.RawReports{}, false
	}
	matches := 0
	for _, agents := range n.hostAgents {
		for _, raw := range agents {
			if raw.PaneID == pane {
				if raw.Agent != agyAgent ||
					n.agyHerdrReportedLocked(raw) != rep.Herdr() ||
					n.agyHookReportedLocked(raw.PaneID) != rep.Hook() {
					return panebind.RawReports{}, false
				}
				matches++
			} else {
				if rep.Herdr() != "" && n.agyPaneClaimsLocked(raw, rep.Herdr()) {
					return panebind.RawReports{}, false
				}
				if rep.Hook() != "" && rep.Hook() != rep.Herdr() && n.agyPaneClaimsLocked(raw, rep.Hook()) {
					return panebind.RawReports{}, false
				}
			}
		}
	}
	if matches != 1 {
		return panebind.RawReports{}, false
	}
	return rep, true
}

func (n *Node) agyConversationClaimedElsewhereLocked(pane, conversation string) bool {
	for _, agents := range n.hostAgents {
		for _, raw := range agents {
			if raw.PaneID != pane && n.agyPaneClaimsLocked(raw, conversation) {
				return true
			}
		}
	}
	return false
}

// A disagreement invalidates the reporting pane's own identity. Both reports still count against other panes so
// neither conversation is exposed while ownership is contested. Cleared conversations for this pane are ignored.
func (n *Node) agyPaneClaimsLocked(a host.Agent, conversation string) bool {
	return a.Agent == agyAgent && (n.agyHerdrReportedLocked(a) == conversation ||
		n.agyHookReportedLocked(a.PaneID) == conversation)
}

func agySubagentSteps(steps []agyStep) []agysubagent.Step {
	out := make([]agysubagent.Step, len(steps))
	for i, s := range steps {
		var calls []*agysubagent.ToolCall
		if len(s.ToolCalls()) > 0 {
			calls = make([]*agysubagent.ToolCall, len(s.ToolCalls()))
			for k, tc := range s.ToolCalls() {
				if tc != nil {
					calls[k] = agysubagent.NewToolCall(tc.Name(), tc.Args())
				}
			}
		}
		out[i] = agysubagent.NewStep(s.Seq(), s.Index(), s.Type(), s.Status(), s.CreatedAt(), s.UpdatedAt(), s.Content(), s.Error(), s.Key(), slices.Contains(s.TruncatedFields(), "content"), calls)
	}
	return out
}

func extractAgyParentSubagents(root *os.Root, raw []byte, parent string) (bool, map[string]bool) {
	if !bytes.Contains(raw, []byte("invoke_subagent")) && !bytes.Contains(raw, []byte("send_message")) && !bytes.Contains(raw, []byte("manage_subagents")) {
		return false, nil
	}
	res := agysubagent.Extract(parent, agySubagentSteps(parseAgyStepsMeta(raw, parent)), agysubagent.ExternalReader(root), time.Time{})
	return res.HasInvoke(), res.Children()
}

func (n *Node) agyParentSubagents(dir, parent string) agyParentSubagentInfo {
	if dir == "" || parent == "" || !uuidRe.MatchString(parent) {
		return agyParentSubagentInfo{}
	}
	root, err := agyBrain(dir, parent)
	if err != nil {
		return agyParentSubagentInfo{}
	}
	defer root.Close()

	rel := agyTranscriptPath
	info, err := root.Stat(rel)
	if err != nil || !info.Mode().IsRegular() {
		rel = agyFullTranscriptPath
		info, err = root.Stat(rel)
		if err != nil || !info.Mode().IsRegular() {
			return agyParentSubagentInfo{}
		}
	}

	key := filepath.Join(dir, parent)
	n.mu.Lock()
	if n.agyParentSubs != nil {
		if cached, ok := n.agyParentSubs.get(key); ok && cached.path == rel && sameAgyFile(info, cached.file) && time.Since(info.ModTime()) > time.Second {
			n.mu.Unlock()
			return cached
		}
	}
	n.mu.Unlock()

	raw, err := root.ReadFile(rel)
	if err != nil {
		return agyParentSubagentInfo{}
	}
	raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
	hasInvoke, children := extractAgyParentSubagents(root, raw, parent)
	entry := agyParentSubagentInfo{file: info, path: rel, hasInvoke: hasInvoke, children: children}

	n.mu.Lock()
	if n.agyParentSubs == nil {
		n.agyParentSubs = newLRU[string, agyParentSubagentInfo](256)
	}
	n.agyParentSubs.put(key, entry)
	n.mu.Unlock()
	return entry
}

// agyConversation resolves the pane's active parent agy conversation while ignoring
// built-in subagent conversation IDs reported via inherited HERDR_PANE_ID hooks (#13336, #32816).
func (n *Node) agyConversation(id, pane string) string {
	for range 3 {
		n.mu.Lock()
		rep, ok := n.rawAgyReportsLocked(id, pane)
		if !ok {
			delete(n.agyBound, pane)
			n.mu.Unlock()
			return ""
		}
		bound := n.agyBound[pane]
		if bound.conversation != "" && n.agyConversationClaimedElsewhereLocked(pane, bound.conversation) {
			bound = agyPaneBinding{}
			delete(n.agyBound, pane)
		}
		if bound.verified && bound.conversation != "" && !n.agyIsClearedLocked(pane, bound.conversation) {
			if single, isSingle := rep.Single(); isSingle && bound.conversation == single {
				n.mu.Unlock()
				return single
			}
			if bound.verifiedFor == rep && rep != (panebind.RawReports{}) {
				n.mu.Unlock()
				return bound.conversation
			}
		}
		cleared := n.agyClearedCopyLocked(pane)
		n.mu.Unlock()

		nextBind, result, keepBound := n.agyBindEnv(n.agyRootFor).ReconcileReports(rep, bound.toBind(), cleared)
		next := agyBindingFrom(nextBind)

		n.mu.Lock()
		cur, curOK := n.rawAgyReportsLocked(id, pane)
		if !curOK || cur != rep {
			n.mu.Unlock()
			continue
		}
		if n.agyIsClearedLocked(pane, next.conversation) {
			delete(n.agyBound, pane)
			n.mu.Unlock()
			return ""
		}
		if next.conversation != "" {
			newCleared := false
			for c := range n.agyCleared[pane] {
				if !cleared[c] {
					newCleared = true
					break
				}
			}
			if newCleared {
				n.mu.Unlock()
				continue
			}
		}
		if next.conversation != "" && n.agyConversationClaimedElsewhereLocked(pane, next.conversation) {
			delete(n.agyBound, pane)
			n.mu.Unlock()
			if keepBound {
				continue
			}
			return ""
		}
		if next.conversation == "" {
			delete(n.agyBound, pane)
		} else {
			if n.agyBound == nil {
				n.agyBound = make(map[string]agyPaneBinding)
			}
			n.agyBound[pane] = next
			if n.agyShown == nil {
				n.agyShown = make(map[string]agyShown)
			}
			n.agyShown[id] = agyShown{conversation: next.conversation, at: time.Now()}
		}
		n.mu.Unlock()
		return result
	}
	return ""
}

// agyNotice is a pane's history while its conversation is not known: one notice, in the node's own language like its
// other lines (one watch serves every client of the session); the hub says it in each client's (transcript_text.go).
func agyNotice(id string) agyHistory {
	return *newAgyHistory().SetToken("agy-pane:" + id).SetSeq(1).SetItems([]proto.Item{{
		ID: "agy#0", Seq: 1, Role: "system", Kind: "notice", Text: i18n.T(i18n.Default, "node-engine.agy_pane_integration"), TS: time.Now().UTC(),
	}})
}

type agyWatch struct {
	pane, fixedConv, history, clientHistory, conversation string
	since                                                 int
	file                                                  *agyPaneFiles
	stepHashes                                            map[int][32]byte
}

type agyWatchBaseline struct {
	history    string
	stepHashes map[int][32]byte
	fromWatch  bool
}

func agyCopyStepHashes(src map[int][32]byte, maxSeq int) map[int][32]byte {
	if len(src) == 0 {
		return nil
	}
	hashes := make(map[int][32]byte, len(src))
	for seq, sum := range src {
		if seq <= maxSeq {
			hashes[seq] = sum
		}
	}
	if len(hashes) == 0 {
		return nil
	}
	return hashes
}

func (n *Node) agyWatchBaselineFor(id string) (agyWatchBaseline, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyWatchHashes == nil {
		return agyWatchBaseline{}, false
	}
	return n.agyWatchHashes.get(id)
}

func (n *Node) agyRecordWatchBaseline(id, history string, hashes map[int][32]byte, fromWatch bool) {
	if history == "" {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyWatchHashes == nil {
		n.agyWatchHashes = newLRU[string, agyWatchBaseline](256)
	}
	if !fromWatch {
		if cur, ok := n.agyWatchHashes.get(id); ok && cur.fromWatch && cur.history == history {
			return
		}
	}
	n.agyWatchHashes.put(id, agyWatchBaseline{
		history:    history,
		stepHashes: hashes,
		fromWatch:  fromWatch,
	})
}

type agyPaneFiles struct {
	source                                             string
	primary, full, receipts, notices, steered, retries os.FileInfo
	unverifiedAppend                                   bool
	screen                                             int // the version of the screen errors read in (agyScreenErrors)
}

func sameAgyFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime() == b.ModTime()
}

func agyStepsHistory(conversation string) agyHistory {
	return *newAgyHistory().SetToken("agy-pane:" + conversation + ":steps:context-resources-v3:lazy-media:checkpoints:wakes:file-links:full-text:tool-headers:projection-v2")
}

func (n *Node) agyReadLock(conversation string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(conversation))
	return &n.agyReadLocks[h.Sum32()%uint32(len(n.agyReadLocks))]
}

// agyOwnSteps copies a fold's steps for the caller to keep and change: the fold stays the transcript's parse, for the
// next read to go on from, which can replace steps in place (a late arrival, a rewind, a running step that finished).
// agyRead restores a truncated reply's full text into its copy (restoreAgyFullText), dropping restored fields from
// TruncatedFields in place, so each step's list is copied too.
func agyOwnSteps(steps []agyStep) []agyStep {
	own := slices.Clone(steps)
	for i := range own {
		own[i].SetTruncatedFields(slices.Clone(own[i].TruncatedFields()))
	}
	return own
}

type agyPageParams struct {
	ItemID            string   `json:"item_id"`
	History           string   `json:"history,omitempty"`
	SinceSeq          int      `json:"since_seq"`
	BeforeSeq         int      `json:"before_seq"`
	AfterSeq          *int     `json:"after_seq"`
	Limit             int      `json:"limit"`
	Turns             int      `json:"turns"`
	FromSeq           int      `json:"from_seq"`
	ThroughSeq        int      `json:"through_seq"`
	UserInputs        bool     `json:"user_inputs"`
	MetaOnly          bool     `json:"meta_only"`
	Highlights        bool     `json:"highlights"`
	PendingToolUseIDs []string `json:"pending_tool_use_ids,omitempty"`
	StarredItemIDs    []string `json:"starred_item_ids,omitempty"`
	FoldWork          bool     `json:"fold_work"`
}

func agyLightItems(items []proto.Item) []proto.Item {
	out := make([]proto.Item, 0, len(items))
	for _, it := range items {
		out = append(out, transcript.LightItem(it))
	}
	return out
}

func agyHistoryWithOutputFullSizes(h agyHistory, root *os.Root, items []proto.Item) {
	if root == nil || len(h.Outputs()) == 0 {
		return
	}
	for i := range items {
		it := &items[i]
		if it.Kind != proto.KindToolResult {
			continue
		}
		step, ok := h.Outputs()[it.ID]
		if !ok {
			continue
		}
		path := filepath.Join(".system_generated", "steps", fmt.Sprint(step), "output.txt")
		if info, err := root.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			if size := int(info.Size()); size > it.FullSize {
				it.FullSize = size
			}
		}
	}
}

func agyIndex(items []proto.Item, seq int) int {
	return sort.Search(len(items), func(i int) bool { return items[i].Seq >= seq })
}

func agyAfter(items []proto.Item, seq int) int {
	return sort.Search(len(items), func(i int) bool { return items[i].Seq > seq })
}

func agyHistoryAfter(h agyHistory, since int) (items []proto.Item, span transcript.Span, more bool) {
	items = h.Items()[agyAfter(h.Items(), since):]
	span = transcript.Span{History: h.Token(), From: since, To: max(since, h.Seq())}
	if len(items) > 500 {
		// Keep every item from the same native step on the same page.
		end := agyAfter(items, items[499].Seq)
		more = end < len(items)
		items = items[:end]
		if more {
			span.To = items[end-1].Seq
		}
	}
	return agyLightItems(items), span, more
}

func agyUserInput(it proto.Item) bool {
	return it.Role == "user" && (it.Kind == proto.KindText || (it.Kind == proto.KindImage && it.ToolUseID == ""))
}

func agyHistoryToolUses(h agyHistory) map[string]proto.Item {
	var uses map[string]proto.Item
	for _, it := range h.Items() {
		if it.Kind == proto.KindToolUse && it.ToolUseID != "" {
			if uses == nil {
				uses = map[string]proto.Item{}
			}
			uses[it.ToolUseID] = it
		}
	}
	return uses
}

func agyHistoryPage(h agyHistory, p agyPageParams) any {
	return agyHistoryPageWith(h, p, "", nil)
}

func agyHistoryPageWith(h agyHistory, p agyPageParams, id string, tv *toolViewTracker) any {
	return agyHistoryPageWithRoot(h, nil, p, id, tv)
}

func agyHistoryPageWithRoot(h agyHistory, root *os.Root, p agyPageParams, id string, tv *toolViewTracker) any {
	if p.UserInputs {
		items := h.Items()
		if p.BeforeSeq > 0 {
			items = items[:agyIndex(items, p.BeforeSeq)]
		}
		if p.Highlights {
			inputs := transcript.UserInputPositionsWithHighlights(items, p.MetaOnly, p.PendingToolUseIDs, p.StarredItemIDs)
			return proto.UserInputIndex{History: h.Token(), Inputs: inputs, Total: len(inputs)}
		}
		if p.MetaOnly {
			var compact transcript.CompactInputIndex
			compact.Add(items)
			return compact.Index(h.Token())
		}
		inputs := transcript.UserInputPositions(items)
		return proto.UserInputIndex{History: h.Token(), Inputs: inputs, Total: len(inputs)}
	}
	items := h.Items()
	if p.ThroughSeq > 0 {
		from, to := agyIndex(items, p.FromSeq), agyAfter(items, p.ThroughSeq)
		items = items[min(from, to):to]
		more := false
		if len(items) > 1000 {
			end := agyAfter(items, items[999].Seq)
			more = end < len(items)
			items = items[:end]
		}
		light := agyLightItems(items)
		agyHistoryWithOutputFullSizes(h, root, light)
		tv.attachWithUses(id, light, false, nil)
		spanFrom := max(0, p.FromSeq-1)
		spanTo := min(h.Seq(), p.ThroughSeq)
		if more && len(items) > 0 {
			spanTo = items[len(items)-1].Seq
		} else if len(items) > 0 {
			spanTo = max(spanTo, items[len(items)-1].Seq)
		}
		if spanTo < spanFrom {
			spanFrom = spanTo
		}
		span := transcript.Span{History: h.Token(), From: spanFrom, To: spanTo}
		return withSpan(map[string]any{"items": light, "more": more}, span, true)
	}
	if p.AfterSeq != nil {
		page, span, more := agyHistoryAfter(h, *p.AfterSeq)
		agyHistoryWithOutputFullSizes(h, root, page)
		tv.attachWithUsesLazy(id, page, true, func() map[string]proto.Item { return agyHistoryToolUses(h) })
		return withSpan(map[string]any{"items": page, "has_more": false, "more_after": more}, span, true)
	}
	span := transcript.Span{History: h.Token(), To: h.Seq()}
	if p.BeforeSeq > 0 {
		items = items[:agyIndex(items, p.BeforeSeq)]
		span.To = 0
		if len(items) > 0 {
			span.To = items[len(items)-1].Seq
		}
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 80
	}
	start := max(0, len(items)-min(limit, 500))
	if p.Turns > 0 {
		turns := min(p.Turns, 10)
		start = max(0, len(items)-2000)
		lastSeq := -1
		for i := len(items) - 1; i >= start; i-- {
			if agyUserInput(items[i]) && items[i].Seq != lastSeq {
				lastSeq = items[i].Seq
				turns--
				if turns == 0 {
					start = i
					break
				}
			}
		}
	}
	if start > 0 {
		start = agyIndex(items, items[start].Seq)
	}
	items = agyLightItems(items[start:])
	agyHistoryWithOutputFullSizes(h, root, items)
	tv.attachWithUsesLazy(id, items, p.BeforeSeq == 0, func() map[string]proto.Item { return agyHistoryToolUses(h) })
	if p.FoldWork && p.BeforeSeq == 0 {
		items = transcript.FoldWorkLatest(items)
	} else if p.FoldWork {
		items = transcript.FoldWork(items)
	}
	return withSpan(map[string]any{"items": nonNil(items), "has_more": start > 0}, span, false)
}

// agyEchoBase returns the current agy pane transcript sequence before a send is typed so echo matching only claims
// USER_INPUT records written after this send.
func (n *Node) agyEchoBase(id, pane string) echoAfter {
	conversation := n.agyConversation(id, pane)
	if conversation == "" {
		return echoAfter{in: echoInTranscript}
	}
	if n.agyConversation(id, pane) != conversation {
		return echoAfter{in: echoInTranscript}
	}
	dir := n.agyRootFor(conversation)
	root, err := agyBrain(dir, conversation)
	if err != nil {
		return echoAfter{in: echoInTranscript}
	}
	defer root.Close()
	h, _, err := n.agyRead(root, filepath.Join(dir, conversation), conversation, nil)
	if err != nil {
		return echoAfter{in: echoInTranscript}
	}
	return echoAfter{seq: h.Seq(), in: echoInTranscript, history: h.Token()}
}

// agyEchoItems matches expected sends against a real agy pane transcript (never placeholder agyNotice items) and
// tags matched lines with their client_msg_id and message source.
func (n *Node) agyEchoItems(id string, items []proto.Item) []proto.Item {
	if !n.echoes.known(id) || len(items) == 0 {
		return items
	}
	if from, ok := n.echoes.waitingFrom(id, echoInTranscript); ok {
		start := agyAfter(items, from)
		if start < len(items) {
			for _, r := range n.echoes.match(id, echoInTranscript, items[start:]) {
				n.notifyEcho(r)
			}
		}
	}
	return n.echoes.tag(id, echoInTranscript, items)
}

func (n *Node) agySubagentCall(ctx context.Context, method, id string, raw json.RawMessage) (any, error, bool) {
	parent, sub, ok := agysubagent.SplitID(id)
	if !ok {
		return nil, nil, false
	}
	var parentConv string
	if a, live := n.agent(parent); live && a.Agent == agyAgent {
		parentConv = n.agyConversation(parent, a.PaneID)
	} else if conv, isAgy := n.agyAnyConversationID(parent); isAgy {
		parentConv = conv
	} else {
		if method == "session.unwatch" {
			n.mu.Lock()
			w := n.watches[id]
			isAgyWatch := w != nil && w.agy != nil
			n.mu.Unlock()
			if isAgyWatch {
				n.unwatch(id)
				return okResult(nil), nil, true
			}
		}
		return nil, nil, false
	}
	if method == "session.unwatch" {
		n.unwatch(id)
		return okResult(nil), nil, true
	}
	switch method {
	case "session.info", proto.MethodSessionSwarm, "session.items", "session.item", "session.image", "session.visualization", "session.watch", proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
	default:
		return nil, nil, false
	}
	if parentConv == "" || !n.agyParentSubagents(n.agyRootFor(parentConv), parentConv).children[sub] {
		return nil, &rpc.Error{Code: codeNotFound, Message: "subagent not found"}, true
	}
	if method == proto.MethodSessionSwarm {
		q, err := agyswarm.ParseRPCQuery(raw)
		if err != nil {
			return nil, err, true
		}
		return n.agySwarmBoardFor(nil, id, sub, "", n.agyRootFor(sub), q), nil, true
	}
	if method == "session.info" {
		info := map[string]any{"session_id": id, "agent": agyAgent, "is_subagent": true, "parent_session_id": parent}
		if u, ok := n.agyTranscriptMeta(sub); ok {
			if u.Model() != "" {
				info["model"] = u.Model()
			}
			info["turns"], info["context_tokens"], info["output_tokens"] = u.Turns(), u.ContextTokens(), u.OutputTokens()
		}
		return info, nil, true
	}
	return n.agyServeConversation(ctx, method, id, "", sub, raw)
}

func (n *Node) agyPaneCall(ctx context.Context, method, id, pane string, raw json.RawMessage) (any, error, bool) {
	switch method {
	case "session.unwatch":
		n.unwatch(id)
		return okResult(nil), nil, true
	case "session.info":
		return n.agyPaneSessionInfo(id, pane), nil, true
	case proto.MethodSessionSwarm:
		res, err := n.sessionSwarm(ctx, id, raw)
		return res, err, true
	case "session.items", "session.item", "session.image", "session.visualization", "session.watch", proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
	default:
		return nil, nil, false
	}
	return n.agyServeConversation(ctx, method, id, pane, "", raw)
}

func (n *Node) agyServeConversation(ctx context.Context, method, id, pane, fixedConv string, raw json.RawMessage) (any, error, bool) {
	var p agyPageParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err, true
	}
	if method == "session.watch" {
		n.watchAgy(rpc.ConnContext(ctx), id, pane, fixedConv, p.SinceSeq, p.History)
		return okResult(nil), nil, true
	}
	convNow := func() string {
		if fixedConv != "" {
			return fixedConv
		}
		return n.agyConversation(id, pane)
	}
	var brainRoot *os.Root
	h := agyNotice(id)
	conversation := convNow()
	if conversation != "" {
		h = agyStepsHistory(conversation)
		dir := n.agyRootFor(conversation)
		root, err := agyBrain(dir, conversation)
		if err == nil {
			brainRoot = root
			defer root.Close()
			h, _, err = n.agyRead(root, filepath.Join(dir, conversation), conversation, nil)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read Antigravity transcript: %w", err), true
		}
		if err == nil && fixedConv == "" && convNow() == conversation {
			h.SetItems(n.agyEchoItems(id, h.Items()))
		}
		if method == "session.image" {
			media, found := h.Media()[p.ItemID]
			if found && convNow() == conversation {
				image, err := agyMediaImage(media, root)
				if convNow() == conversation {
					return image, err, true
				}
			}
		}
		if method == "session.visualization" {
			for _, it := range h.Items() {
				if it.ID == p.ItemID && it.Visualization != nil && convNow() == conversation {
					html, err := vizguard.ReadAgyBrain(dir, conversation, it.Visualization.Path)
					if convNow() == conversation {
						return html, err, true
					}
					break
				}
			}
		}
		if method == "session.item" {
			for _, it := range h.Items() {
				if it.ID != p.ItemID {
					continue
				}
				if step, ok := h.Outputs()[it.ID]; ok {
					path := filepath.Join(".system_generated", "steps", fmt.Sprint(step), "output.txt")
					if output, err := agyReadFile(root, path); err == nil {
						it.Text = agyToolOutput(string(output))
					}
				}
				if convNow() == conversation {
					one := []proto.Item{it}
					n.toolViews.attachWithUses(id, one, false, nil)
					return one[0], nil, true
				}
				break
			}
		}
		if convNow() != conversation {
			h = agyNotice(id)
		}
	}
	if method == "session.item" {
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true // 404, not a gateway failure (#13470)
	}
	if method == "session.image" || method == "session.visualization" {
		return nil, &rpc.Error{Code: codeNotFound, Message: "no " + strings.TrimPrefix(method, "session.")}, true
	}
	if method == proto.MethodSessionInputPreviews || method == proto.MethodSessionItemsWindow {
		res, err := serveSessionNavigation(ctx, agyNavHistory{h: h}, method, raw)
		return res, err, true
	}
	if method == "session.items" && conversation != "" && p.BeforeSeq == 0 && p.AfterSeq == nil && p.ThroughSeq == 0 && !p.UserInputs && len(h.StepHashes()) > 0 {
		n.agyRecordWatchBaseline(id, h.Token(), agyCopyStepHashes(h.StepHashes(), h.Seq()), false)
	}
	return agyHistoryPageWithRoot(h, brainRoot, p, id, &n.toolViews), nil, true
}

func (n *Node) agyPaneSessionInfo(id, pane string) map[string]any {
	info := map[string]any{
		"session_id": id, "agent": agyAgent,
		"context_tokens": 0, "output_tokens": 0, "compactions": 0, "turns": 0,
		"usage_unknown": true,
	}
	if a, ok := n.agent(id); ok {
		info["cwd"] = a.Cwd
		if a.Title != "" {
			info["title"] = a.Title
		}
	}
	if st, ok := n.state.get(id); ok {
		if st.Launcher != "" {
			info["launcher"] = st.Launcher
		}
		if st.Model != "" {
			info["model"] = st.Model
		}
		if st.AppMode != "" {
			info["permission_mode"] = st.AppMode
		}
	}
	if conversation := n.agyConversation(id, pane); conversation != "" {
		if workers, summary := n.agySwarmInfoFor(n.agyRootFor(conversation), conversation); len(workers) > 0 || summary != nil {
			if len(workers) > 0 {
				info["swarm_workers"] = workers
			}
			if summary != nil {
				info["swarm"] = summary
			}
		}
		var breakdown *proto.ContextBreakdown
		if runtimeRow, _, ok := n.runtimes.rowOf(agyAgent + "-" + conversation); ok {
			if runtimeRow.Model != "" {
				info["model"] = runtimeRow.Model
			}
			if _, hasTitle := info["title"]; !hasTitle && runtimeRow.Title != "" {
				info["title"] = runtimeRow.Title
			}
			if runtimeRow.Status != "" {
				info["status"] = runtimeRow.Status
			}
			if runtimeRow.State != "" {
				info["state"] = runtimeRow.State
			}
			if _, hasMode := info["permission_mode"]; !hasMode && runtimeRow.PermissionMode != "" {
				info["permission_mode"] = runtimeRow.PermissionMode
			}
			if runtimeRow.Effort != "" {
				info["effort"] = runtimeRow.Effort
			}
			if runtimeRow.ContextTokens > 0 || runtimeRow.OutputTokensValue() > 0 {
				info["context_tokens"] = int(runtimeRow.ContextTokens)
				info["output_tokens"] = int(runtimeRow.OutputTokensValue())
				delete(info, "usage_unknown")
			}
			n.resolveAgyContext(&runtimeRow, conversation)
			breakdown = runtimeRow.ContextBreakdown()
		} else if u, ok := n.agyTranscriptMeta(conversation); ok {
			if u.Model() != "" {
				info["model"] = u.Model()
			}
			info["compactions"] = u.Compactions()
			info["turns"] = u.Turns()
			if u.HasUsage() {
				info["context_tokens"] = u.ContextTokens()
				info["output_tokens"] = u.OutputTokens()
				delete(info, "usage_unknown")
			}
			row := proto.Session{SessionID: id, Model: u.Model()}
			n.setAgyTranscriptContext(&row, u.agyTranscriptUsage)
			breakdown = row.ContextBreakdown()
		}
		if breakdown != nil {
			info["context_breakdown"] = breakdown
		}
	}
	fromTranscript, _ := info["model"].(string)
	if fromTranscript != "" {
		if shown := n.shownModel(id, fromTranscript); shown != "" {
			info["model"] = shown
		}
	} else if shown := n.shownModel(id, ""); shown != "" {
		info["model"] = shown
	}
	shown, _ := info["model"].(string)
	if shown != "" && !agySameModel(shown, fromTranscript) {
		delete(info, "effort")
	}
	n.mu.Lock()
	m, ok := n.modes[id]
	n.mu.Unlock()
	if ok {
		if m.Mode != "" {
			info["permission_mode"] = m.Mode
		}
		if e := agyShownEffort(m, shown, fromTranscript); e != "" {
			info["effort"] = e
		}
	}
	if info["effort"] == nil && shown != "" {
		if e := agyModelEffort(shown); e != "" {
			info["effort"] = e
		}
	}
	return info
}

func (n *Node) watchAgy(parent context.Context, id, pane, fixedConv string, since int, clientHistory string) {
	n.mu.Lock()
	if cur := n.watches[id]; cur != nil {
		n.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	w := &watch{cancel: cancel, ctx: ctx, parent: parent, id: id, agy: &agyWatch{pane: pane, fixedConv: fixedConv, clientHistory: clientHistory, since: since}}
	n.watches[id] = w
	if !n.pumping {
		n.pumping = true
		go n.watchPump()
	}
	n.mu.Unlock()
	context.AfterFunc(ctx, func() { n.watchEnded(w) })
	n.pollAgyPane(w)
	w.armed.Store(true)
}

func (n *Node) pollAgyPane(w *watch) {
	mu := n.pushLock(w.id)
	mu.Lock()
	defer mu.Unlock()
	if w.ctx.Err() != nil {
		return
	}
	a := w.agy
	convNow := func() string {
		if a.fixedConv != "" {
			return a.fixedConv
		}
		return n.agyConversation(w.id, a.pane)
	}
	h := agyNotice(w.id)
	conversation := convNow()
	var info *agyPaneFiles
	var brainRoot *os.Root
	if conversation != "" {
		h = agyStepsHistory(conversation)
		dir := n.agyRootFor(conversation)
		root, err := agyBrain(dir, conversation)
		if err == nil {
			brainRoot = root
			defer root.Close()
			var previous *agyPaneFiles
			if a.conversation == conversation {
				previous = a.file
			}
			h, info, err = n.agyRead(root, filepath.Join(dir, conversation), conversation, previous)
		}
		if err != nil && (!errors.Is(err, os.ErrNotExist) || a.file != nil && a.conversation == conversation) {
			return
		}
		if h.Token() == "" || convNow() != conversation {
			return
		}
		if a.fixedConv == "" {
			h.SetItems(n.agyEchoItems(w.id, h.Items()))
		}
	}
	since := a.since
	initial := a.history == ""
	clientSince := initial && since > 0
	if initial && since == 0 {
		a.since = h.Seq() // the first page is the subscriber's backlog
		since = h.Seq()
	}
	var baseline agyWatchBaseline
	var hasBaseline bool
	if clientSince {
		baseline, hasBaseline = n.agyWatchBaselineFor(w.id)
	}
	clientHistoryMismatch := initial && a.clientHistory != "" && a.clientHistory != h.Token()
	reset := a.history != "" && a.history != h.Token() || since > h.Seq() ||
		clientHistoryMismatch ||
		(clientSince && hasBaseline && baseline.history != "" && baseline.history != h.Token())
	if reset {
		a.stepHashes = nil
		if convNow() != conversation {
			return
		}
		if !clientHistoryMismatch && a.conversation == "" && conversation != "" && !hasBaseline && agyCanInlineInitialBind(h.Items()) {
			// First bind from the placeholder notice to a tiny brand-new conversation:
			// push its initial items once so echo-tagged first prompts land immediately.
			if n.peer != nil {
				items := agyLightItems(h.Items())
				agyHistoryWithOutputFullSizes(h, brainRoot, items)
				span := transcript.Span{History: h.Token(), From: 0, To: h.Seq()}
				n.toolViews.attachWithUsesLazy(w.id, items, true, func() map[string]proto.Item { return agyHistoryToolUses(h) })
				err := n.peer.NotifyContext(w.ctx, "session.items", withSpan(map[string]any{"session_id": w.id, "items": nonNil(items)}, span, true))
				if err != nil {
					return
				}
			}
		} else if n.peer != nil {
			// Never replay the entire unfolded history from seq 0 over the watch stream:
			// emit a single lightweight history-reset span at the new tip so subscribed
			// clients reload only the folded latest window on demand.
			span := transcript.Span{History: h.Token(), From: h.Seq(), To: h.Seq()}
			err := n.peer.NotifyContext(w.ctx, "session.items", withSpan(map[string]any{"session_id": w.id, "items": []proto.Item{}}, span, true))
			if err != nil {
				return
			}
		}
		a.since, since = h.Seq(), h.Seq()
		a.history = h.Token()
	} else if len(h.StepHashes()) > 0 {
		var updated []proto.Item
		var compare map[int][32]byte
		if !initial && len(a.stepHashes) > 0 {
			compare = a.stepHashes
		} else if clientSince && hasBaseline && len(baseline.stepHashes) > 0 {
			compare = baseline.stepHashes
		}
		if len(compare) > 0 {
			// Push in-place updates for steps at or before `since` (such as a RUNNING step
			// finishing with new content) without bumping the history token or resetting the watcher.
			for _, it := range h.Items() {
				if it.Seq > since {
					break
				}
				curHash, ok := h.StepHashes()[it.Seq]
				if !ok {
					continue
				}
				if prevHash, seen := compare[it.Seq]; !seen || prevHash != curHash {
					updated = append(updated, it)
				}
			}
		} else if clientSince && !hasBaseline {
			// Cold watch rebuild with client since > 0 and no prior step-hash baseline
			// (for example after a node restart): push a bounded trailing turn at seq <= since
			// so any in-place completion written while unwatched is reconciled.
			updated = agyLastTurnItems(h.Items()[:agyAfter(h.Items(), since)])
		}
		if len(updated) > 0 {
			if convNow() != conversation {
				return
			}
			if n.peer != nil {
				span := transcript.Span{History: h.Token(), From: since, To: since}
				light := agyLightItems(updated)
				agyHistoryWithOutputFullSizes(h, brainRoot, light)
				n.toolViews.attachWithUsesLazy(w.id, light, true, func() map[string]proto.Item { return agyHistoryToolUses(h) })
				err := n.peer.NotifyContext(w.ctx, "session.items", withSpan(map[string]any{"session_id": w.id, "items": light}, span, true))
				if err != nil {
					return
				}
			}
		}
	}
	for since < h.Seq() {
		items, span, more := agyHistoryAfter(h, since)
		agyHistoryWithOutputFullSizes(h, brainRoot, items)
		if convNow() != conversation {
			return
		}
		if n.peer != nil {
			n.toolViews.attachWithUsesLazy(w.id, items, true, func() map[string]proto.Item { return agyHistoryToolUses(h) })
			err := n.peer.NotifyContext(w.ctx, "session.items", withSpan(map[string]any{"session_id": w.id, "items": items}, span, true))
			if err != nil {
				return
			}
		}
		a.since, since = span.To, span.To
		a.history = h.Token()
		if !more {
			break
		}
	}
	a.stepHashes = agyCopyStepHashes(h.StepHashes(), a.since)
	a.history, a.file, a.conversation = h.Token(), info, conversation
	if len(a.stepHashes) > 0 {
		n.agyRecordWatchBaseline(w.id, h.Token(), a.stepHashes, true)
	}
}

const (
	agyInlineBindMaxItems  = 8
	agyInlineBindMaxBytes  = 32 << 10
	agyInitialTailMaxItems = 64
	agyInitialTailMaxBytes = 64 << 10
)

func agyTailWithinBudget(items []proto.Item) bool {
	if len(items) == 0 || len(items) > agyInitialTailMaxItems {
		return false
	}
	total := 0
	for _, it := range items {
		total += itemSize(transcript.LightItem(it))
		if total > agyInitialTailMaxBytes {
			return false
		}
	}
	return true
}

func agyLastTurnItems(items []proto.Item) []proto.Item {
	if len(items) == 0 {
		return nil
	}
	start := -1
	for i := len(items) - 1; i >= 0; i-- {
		if agyUserInput(items[i]) {
			start = agyIndex(items, items[i].Seq)
			break
		}
	}
	if start < 0 {
		start = agyIndex(items, items[len(items)-1].Seq)
	}
	tail := items[start:]
	if agyTailWithinBudget(tail) {
		return tail
	}
	tipStart := agyIndex(items, items[len(items)-1].Seq)
	return items[tipStart:]
}

func agyCanInlineInitialBind(items []proto.Item) bool {
	if len(items) == 0 || len(items) > agyInlineBindMaxItems {
		return false
	}
	total := 0
	for _, it := range items {
		total += itemSize(transcript.LightItem(it))
		if total > agyInlineBindMaxBytes {
			return false
		}
	}
	return true
}
