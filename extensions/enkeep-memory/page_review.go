package main

// page_review.go is the PR 2 review queue: one shared read-only classification of
// proposals, the priority/normal/later/record groups, explicit multi-select batch
// confirm/ignore, and in-place paging.
//
// Every count, the home reminder and the overview card come from reviewGroups so
// the three surfaces can never disagree. Only pages that really render proposal
// rows collect their ids for markShown; group summaries and confirmation summaries
// never start the expiry clock for proposals that were not displayed.
//
// Paging and group switching are plain ui.action responses that replace the view in
// place: they carry no Push, so browsing ten pages never deepens the host's
// navigation stack. Only a K- proposal detail opens a pushed page.
//
// The batch selection survives paging through an in-memory session keyed by the
// state's BID: the persisted state is capped at 16 KiB, while a fingerprint per
// selected proposal would not fit a long queue. The multichoice field is read with
// UIRequest.Multi, which decodes the JSON string array the SDK protocol uses; the
// legacy comma/newline splitter is never involved.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Review groups. "priority" keeps the PR 1 value so stored states and deep links
// keep resolving; "" and "all" both mean the whole actionable queue.
const (
	reviewGroupAll     = "all"
	reviewGroupNormal  = "normal"
	reviewGroupLater   = "later"
	reviewGroupRecord  = "record"
	reviewBatchSelect  = "select"
	reviewBatchConfirm = "confirm"
	reviewBatchAccept  = "accept"
	reviewBatchReject  = "reject"

	reviewGroupAction   = "review:group"
	reviewBatchOpen     = "review:batch:open"
	reviewBatchReview   = "review:batch_review"
	reviewBatchRejectOp = "review:batch_reject"
	reviewBatchApply    = "review:batch_apply"
	reviewBatchBack     = "review:batch_back"
	reviewBatchCancel   = "review:batch_cancel"
	reviewIDsField      = "review_ids"

	reviewBatchSessionCap = 64
	reviewFeedbackCap     = 32
	// reviewTicketTTL bounds a confirmation snapshot. A ticket older than this is
	// rejected on apply and shown as expired on the confirm page; the user selects
	// again so fingerprints match the current queue.
	reviewTicketTTL = 15 * time.Minute
)

// reviewFeedback is the in-memory result of one batch run, rendered back on the
// group page through page.FB. It never enters persisted state.
type reviewFeedback struct {
	Action  string
	Applied int
	Stale   int // gone/changed/already-decided, not executed
	Blocked int // held/blocked/shadow: not applied, concrete reason kept
	Failed  int
	Lines   []string
}

// reviewBatchSession holds one cross-page selection. Pages records the exact
// candidate ids rendered for each picker offset, so a submit can only replace the
// checks on the page the user actually saw (P1-3). Every field is accessed under
// reviewBatchMu; accessors return copies.
type reviewBatchSession struct {
	ID            string
	IDs           []string
	Pages         map[string][]string
	SourceGroup   string
	SourceSub     string
	PickerSub     string
	CandidateN    int               // candidate count when the picker opened
	CandidateHash [sha256.Size]byte // ordered IDs at open
	QueueDrifted  bool
}

// reviewConfirmTicket is the immutable, one-shot confirmation snapshot: it binds
// the action, the exact ids and their content fingerprints. Consuming it removes
// it, so a duplicated apply is rejected (P1-1). Drift says the picker queue moved
// after a page was rendered, so the confirm page asks for a re-check.
type reviewConfirmTicket struct {
	ID        string
	Action    string
	Specs     []curate.BatchSpec
	Drift     bool
	CreatedAt time.Time
}

// reviewGroups is the single classification shared by home, the overview card and
// the review page. The groups are mutually exclusive and cover every proposal that
// can appear in the queue: Priority+Normal are pending decisions, Later is shelved,
// Record holds blocked/held/unread-auto items.
type reviewGroups struct {
	All      []*store.Proposal
	Priority []*store.Proposal
	Normal   []*store.Proposal
	Later    []*store.Proposal
	Record   []*store.Proposal
}

// activeProposal reports whether a proposal is still part of the review queue.
func activeProposal(p *store.Proposal) bool {
	if p == nil {
		return false
	}
	switch p.Status {
	case "pending", "later", "blocked", "held":
		return true
	case "auto":
		return !p.Acked
	}
	return false
}

// reviewGroupsClassify classifies the queue in stored order. It is a pure read:
// callers decide locking and snapshots.
func reviewGroupsClassify(st *store.State) reviewGroups {
	var g reviewGroups
	if st == nil {
		return g
	}
	for _, p := range st.Proposals {
		if !activeProposal(p) {
			continue
		}
		g.All = append(g.All, p)
		switch {
		case p.Status == "pending" && (curate.IsHighLeverageKind(p.Kind) || p.Risk == "high"):
			g.Priority = append(g.Priority, p)
		case p.Status == "pending":
			g.Normal = append(g.Normal, p)
		case p.Status == "later":
			g.Later = append(g.Later, p)
		default: // blocked, held, auto && !Acked
			g.Record = append(g.Record, p)
		}
	}
	return g
}

// groupProposals returns the ordered list for one group key. Unknown keys mean All.
func groupProposals(g reviewGroups, group string) []*store.Proposal {
	switch group {
	case reviewPriority:
		return g.Priority
	case reviewGroupNormal:
		return g.Normal
	case reviewGroupLater:
		return g.Later
	case reviewGroupRecord:
		return g.Record
	default:
		return g.All
	}
}

// reviewGroupTitle is the page title for a group; priority keeps its PR 1 title.
func reviewGroupTitle(t tr, group string) string {
	switch group {
	case reviewPriority:
		return t.s("建议先看", "Review first")
	case reviewGroupNormal:
		return t.s("常规建议", "Normal suggestions")
	case reviewGroupLater:
		return t.s("稍后处理", "Shelved for later")
	case reviewGroupRecord:
		return t.s("处理记录", "Records")
	default:
		return t.s("待确认", "Review")
	}
}

// normalizeGroup maps any stored Show value to a known group.
func normalizeGroup(show string) string {
	switch show {
	case reviewPriority, reviewGroupNormal, reviewGroupLater, reviewGroupRecord, reviewGroupAll:
		return show
	default:
		return reviewGroupAll
	}
}

func batchExcludedReason(p *store.Proposal) string {
	return curate.BatchExcludedReason(p)
}

// batchCandidate reports whether a normal proposal can be decided through the
// explicit multi-select flow.
func batchCandidate(p *store.Proposal) bool {
	return batchExcludedReason(p) == ""
}

// batchCandidates are the selectable proposals in stored order.
func batchCandidates(g reviewGroups) []*store.Proposal {
	var out []*store.Proposal
	for _, p := range g.Normal {
		if batchCandidate(p) {
			out = append(out, p)
		}
	}
	return out
}

// proposalDirection gives the operation direction shown before a row title so a
// withdrawal can never read as a write (P1-4).
func proposalDirection(t tr, p *store.Proposal) string {
	var ch curate.Change
	_ = json.Unmarshal(p.Change, &ch)
	switch p.Kind {
	case "person_card":
		if ch.Profile == nil || ch.Profile.Empty() {
			return t.s("撤下画像", "Withdraw profile")
		}
		return t.s("写入画像", "Write profile")
	case "remove_members":
		return t.s("移除成员", "Remove members")
	case "graph_merge":
		return t.s("合并节点", "Merge nodes")
	case "remove_alias":
		return t.s("删除别名", "Remove alias")
	case "project_pause":
		return t.s("暂停项目", "Pause project")
	case "not_a_person":
		return t.s("标记非人", "Mark not a person")
	case "owner_as_person":
		return t.s("标记为本人", "Mark as owner")
	case "mail_downgrade":
		return t.s("降级邮件", "Downgrade mail")
	default:
		if action := ch.Action; action != "" {
			return t.s("处理", "Action")
		}
		return t.s("确认写入", "Confirm write")
	}
}

// The stored Detail often explains why, while Change specifies what will be written.
func proposalChangeSummary(t tr, p *store.Proposal) string {
	if p == nil {
		return ""
	}
	var ch curate.Change
	if json.Unmarshal(p.Change, &ch) == nil {
		switch {
		case ch.From != "" || ch.Into != "":
			return ch.From + " → " + ch.Into
		case len(ch.IDs) > 0:
			return t.f("%d 个候选，需要逐条选择", "%d candidates; choose one", len(ch.IDs))
		case ch.TargetText != "":
			return ch.TargetText
		}
		var parts []string
		if ch.PinLine != "" {
			parts = append(parts, ch.PinLine)
		}
		if ch.Update != nil {
			u := *ch.Update
			if len(u.RemoveAliases) > 0 {
				return t.s("删除别名 ", "Remove aliases ") + strings.Join(u.RemoveAliases, "、")
			}
			if u.Relevance != nil {
				parts = append(parts, t.f("相关性改为 %d", "Relevance %d", *u.Relevance))
				u.Relevance = nil
			}
			if u.Lock != nil {
				parts = append(parts, t.f("锁定 %t", "Lock %t", *u.Lock))
				u.Lock = nil
			}
			// Show additional supplied values, excluding the target (shown separately)
			// and evidence metadata. PinLine replaces Pinned during prepareWrite.
			if ch.PinLine != "" {
				u.Pinned = nil
			}
			raw, _ := json.Marshal(u)
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(raw, &fields)
			delete(fields, "kind")
			delete(fields, "id")
			delete(fields, "evidence")
			if len(fields) > 0 {
				values, _ := json.Marshal(fields)
				parts = append(parts, string(values))
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " · ")
		}
	}
	if d := strings.TrimSpace(p.Detail); d != "" {
		return d
	}
	return p.Title
}

func proposalWriteTarget(p *store.Proposal) string {
	var ch curate.Change
	if json.Unmarshal(p.Change, &ch) == nil && ch.Update != nil && ch.Update.Kind != "" && ch.Update.ID != "" {
		return ch.Update.Kind + "/" + ch.Update.ID
	}
	return p.Target
}

// batchChoiceLabel is the self-contained one-line label for a multichoice
// option. Host downgrade renders the same string as a legacy toggle label, so it
// must carry direction, real target and the concrete change (P1-4).
func batchChoiceLabel(t tr, p *store.Proposal) string {
	dir := proposalDirection(t, p)
	title := short(p.Title, 40)
	target := short(proposalWriteTarget(p), 28)
	change := short(proposalChangeSummary(t, p), 56)
	label := dir + " · " + title
	if target != "" {
		label += " · " + target
	}
	if change != "" && change != title {
		label += "：" + change
	}
	return clipRunes(label, 160)
}

// batchConfirmSub is the full detail line on a confirmation row.
func batchConfirmSub(t tr, p *store.Proposal) string {
	parts := []string{curate.ProposalKinds[p.Kind].Title, p.ID}
	if target := strings.TrimSpace(proposalWriteTarget(p)); target != "" {
		parts = append(parts, target)
	}
	sub := strings.Join(parts, " · ")
	if change := strings.TrimSpace(proposalChangeSummary(t, p)); change != "" {
		sub += " · " + change
	}
	return sub
}

// parseMultiChoiceIDs decodes a multichoice value exactly as the SDK protocol
// specifies: a JSON string array. It never splits commas or newlines (splitMulti is
// the legacy path for other fields). Duplicates are removed in first-seen order;
// malformed or non-array values yield no ids, which the caller treats as an empty
// selection. UIRequest.Multi is the SDK entry point and calls the same decoding.
func parseMultiChoiceIDs(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil
	}
	return uniqueIDs(ids)
}

// uniqueIDs de-duplicates while preserving order and trimming blanks.
func uniqueIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// ---- in-memory sessions and result feedback -----------------------------------------------

// newBatchToken returns an unpredictable, restart-independent token. A process
// counter would repeat after restart and let a stale state id reuse a session.
func newBatchToken(prefix string) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// rand.Read failing is not recoverable in practice; fall back to time so
		// the id stays unique within the process.
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return prefix + "-" + hex.EncodeToString(b[:])
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// putReviewBatch stores a selection session and returns its token. The caller's
// session slice is copied so later caller mutation cannot race the map.
func (a *app) putReviewBatch(sess *reviewBatchSession) string {
	if a == nil || sess == nil {
		return ""
	}
	a.reviewBatchMu.Lock()
	defer a.reviewBatchMu.Unlock()
	if a.reviewBatch == nil {
		a.reviewBatch = map[string]*reviewBatchSession{}
	}
	sess.ID = newBatchToken("rbs")
	stored := sess.clone()
	a.reviewBatch[stored.ID] = stored
	a.reviewBatchOrder = append(a.reviewBatchOrder, stored.ID)
	for len(a.reviewBatchOrder) > reviewBatchSessionCap {
		oldest := a.reviewBatchOrder[0]
		a.reviewBatchOrder = a.reviewBatchOrder[1:]
		delete(a.reviewBatch, oldest)
	}
	return stored.ID
}

// getReviewBatchCopy returns a deep copy of the session. Callers never receive
// the live slices/maps, so reads and later writes stay race-free.
func (a *app) getReviewBatchCopy(id string) *reviewBatchSession {
	if a == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	a.reviewBatchMu.Lock()
	defer a.reviewBatchMu.Unlock()
	sess := a.reviewBatch[id]
	if sess == nil {
		return nil
	}
	return sess.clone()
}

func (sess *reviewBatchSession) clone() *reviewBatchSession {
	cp := *sess
	cp.IDs = cloneStrings(sess.IDs)
	cp.Pages = make(map[string][]string, len(sess.Pages))
	for k, v := range sess.Pages {
		cp.Pages[k] = cloneStrings(v)
	}
	return &cp
}

func candidateHash(candidates []*store.Proposal) [sha256.Size]byte {
	h := sha256.New()
	for _, p := range candidates {
		fmt.Fprintf(h, "%d:%s", len(p.ID), p.ID)
	}
	return [sha256.Size]byte(h.Sum(nil))
}

// updateReviewBatch applies mutate to the live session under the lock. mutate
// receives the live session and must replace slices rather than retain pointers.
func (a *app) updateReviewBatch(id string, mutate func(*reviewBatchSession)) *reviewBatchSession {
	a.reviewBatchMu.Lock()
	defer a.reviewBatchMu.Unlock()
	sess := a.reviewBatch[id]
	if sess == nil {
		return nil
	}
	mutate(sess)
	return sess.clone()
}

func (a *app) dropReviewBatch(id string) {
	if a == nil || strings.TrimSpace(id) == "" {
		return
	}
	a.reviewBatchMu.Lock()
	defer a.reviewBatchMu.Unlock()
	delete(a.reviewBatch, id)
}

// putReviewTicket stores an immutable one-shot confirmation snapshot. The stored
// record is a copy, so the caller's struct/slice can never mutate the map.
func (a *app) putReviewTicket(tk *reviewConfirmTicket) string {
	if a == nil || tk == nil {
		return ""
	}
	a.reviewBatchMu.Lock()
	defer a.reviewBatchMu.Unlock()
	return a.putReviewTicketLocked(tk)
}

func (a *app) putReviewTicketLocked(tk *reviewConfirmTicket) string {
	if a.reviewTickets == nil {
		a.reviewTickets = map[string]*reviewConfirmTicket{}
	}
	id := newBatchToken("rbt")
	stored := &reviewConfirmTicket{
		ID:        id,
		Action:    tk.Action,
		Specs:     append([]curate.BatchSpec(nil), tk.Specs...),
		Drift:     tk.Drift,
		CreatedAt: time.Now(),
	}
	a.reviewTickets[id] = stored
	a.reviewTicketsOrder = append(a.reviewTicketsOrder, id)
	for len(a.reviewTicketsOrder) > reviewBatchSessionCap {
		oldest := a.reviewTicketsOrder[0]
		a.reviewTicketsOrder = a.reviewTicketsOrder[1:]
		delete(a.reviewTickets, oldest)
	}
	return id
}

// ticketExpired reports whether a confirmation snapshot is older than the TTL.
func ticketExpired(tk *reviewConfirmTicket) bool {
	return tk != nil && time.Since(tk.CreatedAt) > reviewTicketTTL
}

// getReviewTicketCopy returns a deep copy of a confirm ticket for rendering.
func (a *app) getReviewTicketCopy(id string) *reviewConfirmTicket {
	if a == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	a.reviewBatchMu.Lock()
	defer a.reviewBatchMu.Unlock()
	tk := a.reviewTickets[id]
	if tk == nil {
		return nil
	}
	return &reviewConfirmTicket{
		ID:        tk.ID,
		Action:    tk.Action,
		Specs:     append([]curate.BatchSpec(nil), tk.Specs...),
		Drift:     tk.Drift,
		CreatedAt: tk.CreatedAt,
	}
}

// consumeReviewTicket atomically removes and returns the ticket. A second apply
// with the same token finds nothing and is rejected.
func (a *app) consumeReviewTicket(id string) *reviewConfirmTicket {
	if a == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	a.reviewBatchMu.Lock()
	defer a.reviewBatchMu.Unlock()
	tk := a.reviewTickets[id]
	if tk == nil {
		return nil
	}
	delete(a.reviewTickets, id)
	return &reviewConfirmTicket{ID: tk.ID, Action: tk.Action, Specs: append([]curate.BatchSpec(nil), tk.Specs...), Drift: tk.Drift, CreatedAt: tk.CreatedAt}
}

func (a *app) dropReviewTicket(id string) {
	if a == nil || strings.TrimSpace(id) == "" {
		return
	}
	a.reviewBatchMu.Lock()
	defer a.reviewBatchMu.Unlock()
	delete(a.reviewTickets, id)
}

func (a *app) putReviewFeedback(fb *reviewFeedback) string {
	if a == nil || fb == nil {
		return ""
	}
	a.reviewFBMu.Lock()
	defer a.reviewFBMu.Unlock()
	if a.reviewFB == nil {
		a.reviewFB = map[string]*reviewFeedback{}
	}
	a.reviewFBSeq++
	id := fmt.Sprintf("rbfb-%d", a.reviewFBSeq)
	a.reviewFB[id] = fb
	a.reviewFBOrder = append(a.reviewFBOrder, id)
	for len(a.reviewFBOrder) > reviewFeedbackCap {
		oldest := a.reviewFBOrder[0]
		a.reviewFBOrder = a.reviewFBOrder[1:]
		delete(a.reviewFB, oldest)
	}
	return id
}

func (a *app) getReviewFeedback(id string) *reviewFeedback {
	if a == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	a.reviewFBMu.Lock()
	defer a.reviewFBMu.Unlock()
	return a.reviewFB[id]
}

// reviewFeedbackSection renders the last batch outcome with its per-item reasons.
func (a *app) reviewFeedbackSection(t tr, fbID string) wire.Section {
	fb := a.getReviewFeedback(fbID)
	if fb == nil {
		return wire.Section{}
	}
	action := t.s("批量忽略", "Batch dismiss")
	if fb.Action == reviewBatchAccept {
		action = t.s("批量确认", "Batch confirm")
	}
	title := t.f("%s完成：已应用 %d 条，跳过 %d 条，受阻 %d 条，失败 %d 条",
		"%s finished: %d applied, %d skipped, %d blocked, %d failed", action, fb.Applied, fb.Stale, fb.Blocked, fb.Failed)
	items := []wire.Component{secondary(title)}
	// The view allows at most 300 items across sections; a batch can touch 64
	// ids and a run of failures would otherwise push the result over the cap.
	const feedbackLinesShown = 20
	shown := fb.Lines
	if len(shown) > feedbackLinesShown {
		shown = shown[:feedbackLinesShown]
	}
	for _, line := range shown {
		// Every text component is capped at 2000 runes by the hub schema check;
		// an error string from the source can be arbitrarily long. short cuts to
		// exactly n runes including its ellipsis.
		items = append(items, secondary(short(line, wire.StringMost)))
	}
	if rest := len(fb.Lines) - len(shown); rest > 0 {
		items = append(items, secondary(t.f("其余 %d 条结果未逐条列出。", "%d more results are not listed one by one.", rest)))
	}
	tone := wire.TonePositive
	if fb.Failed > 0 {
		tone = wire.ToneDanger
	} else if fb.Blocked > 0 || fb.Stale > 0 {
		tone = wire.ToneCaution
	}
	items[0] = wire.Component{Type: wire.ComponentText, Text: title, Tone: tone}
	return wire.Section{Title: t.s("处理结果", "Batch result"), Items: items}
}

// ---- page rendering ------------------------------------------------------------------------

// reviewPage renders the whole review tab, including the batch picker and the
// batch confirmation step. version decides whether the group switch is a
// segmented control (UI v2+) or plain rows (UI v1, whose host drops segmented).
func (a *app) reviewPage(t tr, s *page, version int) *wire.View {
	st, done := a.readWithLedgers(store.LedgerDomainProposals, store.LedgerDomainApplied)
	g := reviewGroupsClassify(st)
	v := &wire.View{Title: t.s("待确认", "Review")}
	if head := a.reviewStatusHead(t, st); len(head.Items) > 0 {
		v.Sections = append(v.Sections, head)
	}
	if sec := a.reviewFeedbackSection(t, s.FB); len(sec.Items) > 0 {
		v.Sections = append(v.Sections, sec)
	}

	// Build sections while the read snapshot is held, release it, and only then
	// mark shown: TryMarkShown takes the store lock, so calling it while the read
	// lock is still held would queue the marks behind the lock and break the
	// synchronous persistence contract.
	var secs []wire.Section
	var shown []string
	switch s.Batch {
	case reviewBatchSelect:
		secs, shown = a.batchSelectSections(t, g, s)
	case reviewBatchConfirm:
		secs, shown = a.batchConfirmSections(t, st, *s)
	default:
		group := normalizeGroup(s.Show)
		v.Title = reviewGroupTitle(t, group)
		secs, shown = a.reviewGroupSections(t, g, group, *s, version)
	}
	done()
	v.Sections = append(v.Sections, secs...)
	a.markShown(shown)
	return v
}

// reviewStatusHead repeats the status lines listPage used to put above the queue.
func (a *app) reviewStatusHead(t tr, st *store.State) wire.Section {
	head := wire.Section{}
	c := a.c
	if cfg := c.Config(); cfg.Shadow(st.Installed, time.Now()) {
		head.Items = append(head.Items, secondary(fmt.Sprintf("影子期（前 %d 天）：只提议、不改知识库。点「对」「不对」帮它校准，各类提议的准确率够了再开自动合入。", cfg.ShadowDays)))
	}
	if p, ok := c.Live.Progress(); ok {
		head.Items = append(head.Items, wire.Component{Type: wire.ComponentText, Text: progressText(p, time.Now()) + "。下面是上次整理完的结果，跑完会更新。", Tone: wire.ToneCaution})
	}
	a.mu.Lock()
	if a.running != "" && !strings.HasPrefix(a.running, "daily") && !strings.HasPrefix(a.running, "weekly") {
		head.Items = append(head.Items, secondary("正在运行："+a.running))
	}
	if a.lastErr != "" {
		head.Items = append(head.Items, wire.Component{Type: wire.ComponentText, Text: "上次运行出错：" + a.lastErr, Tone: wire.ToneDanger})
	}
	a.mu.Unlock()
	return head
}

// reviewGroupSections builds the group switch, the count summary and the paged rows.
func (a *app) reviewGroupSections(t tr, g reviewGroups, group string, s page, version int) ([]wire.Section, []string) {
	var secs []wire.Section
	secs = append(secs, reviewGroupSwitch(t, g, group, version))
	secs = append(secs, reviewGroupSummary(t, g, group))

	items := groupProposals(g, group)
	w := newPager(parseOffset(s.Sub), len(items), reviewPageSize)
	pageItems := items[w.Offset : w.Offset+w.Limit]

	var rows []wire.Component
	var shown []string
	for _, p := range pageItems {
		title := short(p.Title, 60)
		if title == "" {
			title = p.ID
		}
		label := curate.ProposalKinds[p.Kind].Title
		status := statusLabel[p.Status]
		if group == reviewPriority {
			status = t.s("待确认", "Pending")
			label = t.s("可能影响今后的回答", "May affect future answers")
			if p.Risk == "high" {
				label = t.s("高风险", "High risk")
			}
		}
		dst := page{Tab: tabReview, Open: p.ID, Show: group, Sub: s.Sub}
		rows = append(rows, row(title, label+" · "+p.ID, &wire.Badge{Text: status, Tone: riskTone[p.Risk]},
			ext.Open("open:"+p.ID, "", dst, p.ID)))
		if p.Shown == "" {
			shown = append(shown, p.ID)
		}
	}
	if len(rows) == 0 {
		rows = append(rows, empty(reviewEmptyText(t, group)))
	}
	secs = append(secs, wire.Section{Title: pagerTitle(t, w), Items: rows})

	if w.Pages > 1 {
		secs = append(secs, pagerSection(t, "review", w))
	}

	// The explicit batch picker lives on the normal group, which is the set of
	// low-impact suggestions the prototype allows bulk decisions for.
	if group == reviewGroupNormal && len(batchCandidates(g)) > 0 {
		secs = append(secs, wire.Section{Items: []wire.Component{
			button(t.s("批量勾选处理", "Select several to decide"), reviewBatchOpen, ""),
		}})
	}
	// PR 1's priority page kept an explicit way back to the full queue.
	if group == reviewPriority {
		secs = append(secs, wire.Section{Items: []wire.Component{
			button(t.s("查看全部待确认", "View all proposals"), reviewGroupAction+":"+reviewGroupAll, ""),
		}})
	}
	return secs, shown
}

// reviewGroupSwitch is the segmented control on UI v2+; UI v1 loses segmented
// during host downgrade, so it gets ordinary rows whose action id carries the group.
func reviewGroupSwitch(t tr, g reviewGroups, group string, version int) wire.Section {
	type tab struct {
		value, zh, en string
		n             int
	}
	tabs := []tab{
		{reviewGroupAll, "全部", "All", len(g.All)},
		{reviewPriority, "优先", "Priority", len(g.Priority)},
		{reviewGroupNormal, "常规", "Normal", len(g.Normal)},
		{reviewGroupLater, "稍后", "Later", len(g.Later)},
		{reviewGroupRecord, "记录", "Records", len(g.Record)},
	}
	if version < 2 {
		items := make([]wire.Component, 0, len(tabs))
		for _, tb := range tabs {
			title := t.f("%s（%d）", "%s (%d)", t.s(tb.zh, tb.en), tb.n)
			items = append(items, row(title, "", nil, &wire.Action{ID: reviewGroupAction + ":" + tb.value}))
		}
		return wire.Section{Title: t.s("分级", "Groups"), Items: items}
	}
	choices := make([]wire.Choice, 0, len(tabs))
	for _, tb := range tabs {
		choices = append(choices, wire.Choice{Value: tb.value, Title: t.s(tb.zh, tb.en)})
	}
	return wire.Section{Items: []wire.Component{{
		Type:    wire.ComponentSegmented,
		Name:    "group",
		Value:   group,
		Choices: choices,
		Action:  &wire.Action{ID: reviewGroupAction},
	}}}
}

// reviewGroupSummary states the group's meaning and keeps the raw totals checkable.
func reviewGroupSummary(t tr, g reviewGroups, group string) wire.Section {
	decidable := len(g.Priority) + len(g.Normal) + len(g.Later)
	var text string
	switch group {
	case reviewPriority:
		text = t.f("优先处理 %d 条：高影响类型或高风险，建议逐条看依据。",
			"%d priority items: high-impact kinds or high risk; review the evidence one by one.", len(g.Priority))
	case reviewGroupNormal:
		text = t.f("常规 %d 条：可以逐条决定，也可以勾选后批量确认或忽略。",
			"%d normal items: decide one by one, or select several for a batch confirm or dismiss.", len(g.Normal))
	case reviewGroupLater:
		text = t.f("稍后 %d 条：你选择先处理别的；这里可以找回并继续决定。",
			"%d shelved items: find them here and decide when ready.", len(g.Later))
	case reviewGroupRecord:
		text = t.f("记录 %d 条：已自动处理、暂时受阻或被保护的提议，不计入待决定。",
			"%d records: auto-applied, blocked or held proposals; not part of the pending count.", len(g.Record))
	default:
		text = t.f("待决定和稍后处理共 %d 条（优先 %d · 常规 %d · 稍后 %d）；另有记录 %d 条，队列总计 %d 条。",
			"%d to decide or shelved (priority %d · normal %d · later %d); %d records, %d in the queue overall.",
			decidable, len(g.Priority), len(g.Normal), len(g.Later), len(g.Record), len(g.All))
	}
	return wire.Section{Items: []wire.Component{secondary(text)}}
}

func reviewEmptyText(t tr, group string) string {
	switch group {
	case reviewPriority:
		return t.s("没有需要优先处理的变化。", "Nothing needs priority attention.")
	case reviewGroupLater:
		return t.s("没有稍后处理的提议。", "No shelved proposals.")
	case reviewGroupRecord:
		return t.s("没有处理记录。", "No records.")
	default:
		return t.s("这一组已经处理完了。", "This group is clear.")
	}
}

func pagerTitle(t tr, w pagerWindow) string {
	if w.Total <= reviewPageSize {
		return ""
	}
	return t.f("第 %d–%d 条，共 %d 条", "%d–%d of %d", w.From, w.To, w.Total)
}

// batchSelectSections renders one page of checkboxes and the two submit paths.
// Pager buttons submit the field too, so checks on the current page are merged into
// the cross-page session before the offset moves. The exact ids drawn on this page
// are stored in the session as a rendered-page snapshot, which is the only set a
// submit may replace (P1-3).
func (a *app) batchSelectSections(t tr, g reviewGroups, s *page) ([]wire.Section, []string) {
	candidates := batchCandidates(g)
	w := newPager(parseOffset(s.Sub), len(candidates), reviewBatchPageSize)
	// The next submit must name the page we actually rendered after a shrink.
	s.Sub = pagerOffset(w)
	if len(candidates) == 0 {
		return a.batchSelectEmptySections(t, *s), nil
	}
	pageItems := candidates[w.Offset : w.Offset+w.Limit]
	pageKey := s.Sub
	pageIDs := make([]string, 0, len(pageItems))
	for _, p := range pageItems {
		pageIDs = append(pageIDs, p.ID)
	}

	hash := candidateHash(candidates)
	sess := a.updateReviewBatch(s.BID, func(live *reviewBatchSession) {
		live.Pages[pageKey] = pageIDs
		live.PickerSub = pageKey
		live.QueueDrifted = live.QueueDrifted || live.CandidateHash != hash
	})
	if sess == nil {
		msg := expiredSelection(s, t)
		return []wire.Section{{Items: []wire.Component{secondary(msg), button(t.s("重新勾选", "Select again"), reviewBatchOpen, "")}}}, nil
	}
	selected := map[string]bool{}
	for _, id := range sess.IDs {
		selected[id] = true
	}
	var shown []string
	choices := make([]wire.Choice, 0, len(pageItems))
	checked := make([]string, 0, len(pageItems))
	for _, p := range pageItems {
		choices = append(choices, wire.Choice{Value: p.ID, Title: batchChoiceLabel(t, p)})
		if selected[p.ID] {
			checked = append(checked, p.ID)
		}
		if p.Shown == "" {
			shown = append(shown, p.ID)
		}
	}
	value := ""
	if len(checked) > 0 {
		raw, _ := json.Marshal(checked)
		value = string(raw)
	}
	field := wire.Component{
		Type:    wire.ComponentField,
		Name:    reviewIDsField,
		Label:   t.s("勾选要处理的建议", "Select suggestions"),
		Kind:    wire.FieldKindMultichoice,
		Choices: choices,
		Value:   value,
		Detail: t.f("每行写明操作方向、对象和具体变化；只处理勾选条目，确认前再列出。每页最多 %d 条；翻页保留已勾选项。",
			"Each line states the direction, target and change; only checked items run and the changes are listed again. Up to %d per page; paging keeps checks.", reviewBatchPageSize),
	}
	sessCount := len(sess.IDs)
	drift := sess.QueueDrifted
	summary := t.f("可批量的常规建议共 %d 条，当前第 %d–%d 条；已跨页勾选 %d 条。画像撤下、移除成员等复杂操作请逐条确认。",
		"%d batchable normal suggestions, showing %d–%d; %d selected across pages. Profile withdrawal and member removal stay one-by-one.",
		len(candidates), w.From, w.To, sessCount)
	if drift {
		summary = t.f("列表在勾选期间有变化（打开时 %d 条，现在 %d 条）。本页已按当前顺序刷新，请核对后再提交。",
			"The list changed while selecting (%d then %d candidates); this page was refreshed to the current order, please re-check.",
			sess.CandidateN, len(candidates)) + " " + summary
	}
	headItem := secondary(summary)
	if drift {
		headItem = wire.Component{Type: wire.ComponentText, Text: summary, Tone: wire.ToneCaution}
	}
	secs := []wire.Section{
		{Title: t.s("批量勾选", "Select several"), Items: []wire.Component{
			headItem,
			field,
		}},
		{Items: []wire.Component{
			{Type: wire.ComponentButton, Title: t.s("核对所选并确认", "Review selected to confirm"),
				Action: &wire.Action{ID: reviewBatchReview, Submit: true}},
			{Type: wire.ComponentButton, Title: t.s("核对所选并忽略", "Review selected to dismiss"),
				Action: &wire.Action{ID: reviewBatchRejectOp, Submit: true}},
			button(t.s("返回常规列表", "Back to normal list"), reviewBatchCancel, ""),
		}},
	}
	if w.Pages > 1 {
		// Submitting pager carries the current field value so a page's checks are saved.
		secs = append(secs, batchPagerSection(t, w))
	}
	return secs, shown
}

// batchSelectEmptySections is the no-candidate state. It carries no field at all
// and always offers a return action.
func (a *app) batchSelectEmptySections(t tr, s page) []wire.Section {
	return []wire.Section{
		{Title: t.s("批量勾选", "Select several"), Items: []wire.Component{
			empty(t.s("当前没有可批量处理的常规建议；复杂或需要选择的条目请在列表里逐条处理。",
				"No batchable normal suggestions right now; handle complex or choose-one items one by one.")),
		}},
		{Items: []wire.Component{
			button(t.s("返回常规列表", "Back to normal list"), reviewBatchCancel, ""),
		}},
	}
}

// batchPagerSection is the picker pager with Submit on both directions.
func batchPagerSection(t tr, w pagerWindow) wire.Section {
	items := []wire.Component{secondary(t.f("第 %d–%d 条，共 %d 条", "%d–%d of %d", w.From, w.To, w.Total))}
	if w.Offset > 0 {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.s("上一页", "Previous page"),
			Action: &wire.Action{ID: "review:batch:prev", Submit: true}})
	}
	if w.To < w.Total {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.s("下一页", "Next page"),
			Action: &wire.Action{ID: "review:batch:next", Submit: true}})
	}
	return wire.Section{Items: items}
}

// batchConfirmSections re-reads every selected id and lists the concrete changes
// before the final apply. The one-shot ticket pins the action, exact ids and the
// content fingerprints captured when this page opened. Stale or changed items are
// marked and excluded. The confirmation list pages in place; only the displayed
// page is marked shown.
func (a *app) batchConfirmSections(t tr, st *store.State, s page) ([]wire.Section, []string) {
	action := s.BatchAct
	if action != reviewBatchReject {
		action = reviewBatchAccept
	}
	tk := a.getReviewTicketCopy(s.TID)
	expired := ticketExpired(tk)
	specs := []curate.BatchSpec{}
	if tk != nil && tk.Action == action {
		specs = tk.Specs
	} else {
		// A confirm view without a valid ticket (cached/hand-built state): derive
		// ids from the selection session but do not trust it for execution. The
		// apply handler rejects a missing ticket.
		if sess := a.getReviewBatchCopy(s.BID); sess != nil {
			for _, id := range sess.IDs {
				specs = append(specs, curate.BatchSpec{ID: id})
			}
		}
	}

	type confirmRow struct {
		p      *store.Proposal
		state  string // ready | gone | changed | blocked | shadow
		reason string
	}
	var rows []confirmRow
	for _, sp := range specs {
		id := sp.ID
		p := st.Proposal(id)
		if p == nil {
			rows = append(rows, confirmRow{state: "gone", reason: t.s("提议已不存在", "proposal no longer exists")})
			continue
		}
		if p.Status != "pending" {
			rows = append(rows, confirmRow{p: p, state: "gone", reason: t.f("状态已是 %s", "status is now %s", statusLabel[p.Status])})
			continue
		}
		if reason := batchExcludedReason(p); reason != "" {
			switch {
			case reason == "shadow":
				rows = append(rows, confirmRow{p: p, state: "shadow", reason: t.s("影子期请单独判断对错", "Review shadow proposals individually")})
			case p.Needs != "":
				rows = append(rows, confirmRow{p: p, state: "blocked", reason: p.Needs})
			default:
				rows = append(rows, confirmRow{p: p, state: "blocked", reason: t.s("当前不能批量处理，请逐条查看", "No longer eligible for batch review")})
			}
			continue
		}
		if sp.Fingerprint == "" {
			// A snapshot without a fingerprint cannot be executed; mark it so the
			// confirm button never counts it as ready (P1-1).
			rows = append(rows, confirmRow{p: p, state: "changed", reason: t.s("缺少核对快照，请返回重新勾选", "missing checksum; select again")})
			continue
		}
		if curate.ProposalFingerprint(p) != sp.Fingerprint {
			rows = append(rows, confirmRow{p: p, state: "changed", reason: t.s("内容或状态已变化", "content or status changed")})
			continue
		}
		rows = append(rows, confirmRow{p: p, state: "ready"})
	}

	const confirmPageSize = 100
	w := newPager(parseOffset(s.Sub), len(rows), confirmPageSize)
	pageRows := rows[w.Offset : w.Offset+w.Limit]
	ready := 0
	for _, r := range rows {
		if r.state == "ready" {
			ready++
		}
	}

	// Only rows actually drawn on this confirmation page count as shown: the
	// confirmation list pages and later ids must not start the expiry clock.
	var shown []string
	for _, r := range pageRows {
		if r.p != nil && r.p.Shown == "" {
			shown = append(shown, r.p.ID)
		}
	}

	var lines []wire.Component
	for _, r := range pageRows {
		title := r.reason
		sub := ""
		badge := &wire.Badge{Text: t.s("跳过", "Skip"), Tone: wire.ToneCaution}
		if r.p != nil {
			// The title carries the direction + real target + change so a
			// withdrawal is never misread as a write (P1-4).
			title = batchChoiceLabel(t, r.p)
			sub = batchConfirmSub(t, r.p)
		}
		switch r.state {
		case "ready":
			verb := t.s("将确认写入", "will confirm")
			if action == reviewBatchReject {
				verb = t.s("将忽略", "will dismiss")
			}
			badge = &wire.Badge{Text: verb, Tone: wire.TonePositive}
		case "changed":
			badge.Text = t.s("已变化", "Changed")
		case "blocked":
			badge.Text = t.s("需逐条/受阻", "One by one/blocked")
		case "shadow":
			badge.Text = t.s("影子期", "Shadow")
		case "gone":
			badge.Text = t.s("已失效", "Stale")
		}
		if r.reason != "" && r.state != "ready" && r.p != nil {
			sub = strings.TrimSpace(sub + " · " + short(r.reason, 200))
		}
		lines = append(lines, row(title, short(sub, wire.StringMost), badge, nil))
	}

	verb := t.s("确认", "confirm")
	done := t.s("确认所选", "Confirm selected")
	if action == reviewBatchReject {
		verb = t.s("忽略", "dismiss")
		done = t.s("忽略所选", "Dismiss selected")
	}
	headItems := []wire.Component{}
	if expired {
		headItems = append(headItems, wire.Component{Type: wire.ComponentText, Tone: wire.ToneDanger,
			Text: t.s("核对快照已超过有效期，请返回重新勾选后再确认。",
				"The review snapshot expired; go back and select again before confirming.")})
	} else if tk != nil && tk.Drift {
		headItems = append(headItems, wire.Component{Type: wire.ComponentText, Tone: wire.ToneCaution,
			Text: t.s("勾选期间列表顺序或条数发生过变化；下面按勾选时的条目逐条核对，已失效或变化的会跳过。",
				"The queue changed while selecting; items are checked individually below and stale/changed ones are skipped.")})
	}
	secs := []wire.Section{
		{Title: t.s("再次核对", "Review again"),
			Footer: t.f("共选 %d 条，其中 %d 条可以%s；失效、变化、影子期或需逐条处理的不会执行。",
				"%d selected, %d can be %s; stale, changed, shadow or one-by-one items are not executed.", len(rows), ready, verb),
			Items: append(headItems, lines...)},
	}
	var acts []wire.Component
	if ready > 0 && tk != nil && !expired {
		acts = append(acts, wire.Component{Type: wire.ComponentButton,
			Title:  t.f("%s（%d 条）", "%s (%d)", done, ready),
			Action: &wire.Action{ID: reviewBatchApply, Confirm: t.f("确定%s这 %d 条？", "Really %s these %d?", verb, ready)}})
	} else if ready > 0 {
		acts = append(acts, secondary(t.s("核对已过期，请返回重新勾选。", "The review snapshot expired; go back and select again.")))
	}
	acts = append(acts, button(t.s("返回修改", "Back to edit"), reviewBatchBack, ""))
	secs = append(secs, wire.Section{Items: acts})
	if w.Pages > 1 {
		secs = append(secs, pagerSection(t, "review:confirm", w))
	}
	return secs, shown
}

// ---- actions --------------------------------------------------------------------------------

// reviewAction handles all review tab actions that are not rulebook or overview.
// It returns handled=false for unrelated actions. Read-only browsing actions are
// safe while a run holds the store; only review:batch_apply writes.
func (a *app) reviewAction(ctx context.Context, s *page, r *ext.UIRequest, t tr) (string, bool, error) {
	act := r.Action
	values := r.Values
	switch {
	case act == reviewGroupAction:
		s.Show = normalizeGroup(values["group"])
		s.Sub, s.FB = "", ""
		return "", true, nil
	case strings.HasPrefix(act, reviewGroupAction+":"):
		s.Show = normalizeGroup(strings.TrimPrefix(act, reviewGroupAction+":"))
		s.Sub, s.FB = "", ""
		return "", true, nil
	case act == "open:review:all": // cached PR 1 views keep working, in place
		s.Show, s.Sub, s.FB = reviewGroupAll, "", ""
		return "", true, nil
	case act == "open:review:more": // cached PR 1 pager: advance in place
		g := a.currentGroups()
		s.Sub = fmt.Sprint(pageOffsetAfter(s.Sub, len(groupProposals(g, normalizeGroup(s.Show))), reviewPageSize, true))
		return "", true, nil
	case isPagerAction(act, "review"):
		g := a.currentGroups()
		group := normalizeGroup(s.Show)
		s.Sub = fmt.Sprint(pageOffsetAfter(s.Sub, len(groupProposals(g, group)), reviewPageSize, pagerDirection(act, "review")))
		return "", true, nil
	case isPagerAction(act, "review:confirm"):
		// Paging the confirmation list keeps the same one-shot ticket.
		s.Sub = fmt.Sprint(pageOffsetAfter(s.Sub, a.reviewConfirmCount(*s), 100, pagerDirection(act, "review:confirm")))
		return "", true, nil
	case act == reviewBatchOpen:
		// Remember the group and offset the picker was opened from BEFORE
		// resetting Sub to the picker's first page, so cancel/completion returns
		// to that exact list page (P2-6).
		s.ReturnGroup = normalizeGroup(s.Show)
		s.BaseSub = fmt.Sprint(parseOffset(s.Sub))
		s.Batch, s.Sub = reviewBatchSelect, "0"
		s.BatchAct, s.TID, s.FB = "", "", ""
		// Create the session up front so the returned state carries a BID and the
		// picker's first cross-page merge can reuse it.
		st, done := a.readWithLedgers(store.LedgerDomainProposals, store.LedgerDomainApplied)
		candidates := batchCandidates(reviewGroupsClassify(st))
		s.BID = a.putReviewBatch(&reviewBatchSession{SourceGroup: s.ReturnGroup, SourceSub: s.BaseSub, PickerSub: "0", CandidateN: len(candidates), CandidateHash: candidateHash(candidates)})
		done()
		return "", true, nil
	case act == reviewBatchCancel:
		a.dropReviewBatch(s.BID)
		a.dropReviewTicket(s.TID)
		s.Batch, s.BID, s.TID, s.BatchAct = "", "", "", ""
		// Open recorded the source group/offset; a hand-built/older select state
		// without it returns to Normal first page.
		if s.ReturnGroup == "" {
			s.ReturnGroup = reviewGroupNormal
		}
		s.Show = normalizeGroup(s.ReturnGroup)
		s.Sub = s.BaseSub
		return "", true, nil
	case isPagerAction(act, "review:batch"):
		return a.batchPagerAction(s, r, t), true, nil
	case act == reviewBatchReview || act == reviewBatchRejectOp:
		return a.startBatchConfirm(s, r, act, t)
	case act == reviewBatchBack:
		a.dropReviewTicket(s.TID)
		s.TID = ""
		s.Batch = reviewBatchSelect
		// Return to the picker page the user was on when they opened review.
		if sess := a.getReviewBatchCopy(s.BID); sess != nil && sess.PickerSub != "" {
			s.Sub = sess.PickerSub
		} else if s.BaseSub != "" {
			s.Sub = s.BaseSub
		} else {
			s.Sub = "0"
		}
		return "", true, nil
	case act == reviewBatchApply:
		return a.applyBatch(ctx, s, t)
	default:
		return "", false, nil
	}
}

// reviewConfirmCount counts the confirmation rows for pager math. The ticket is
// the authoritative id set for the current confirm step.
func (a *app) reviewConfirmCount(s page) int {
	if tk := a.getReviewTicketCopy(s.TID); tk != nil {
		return len(tk.Specs)
	}
	if sess := a.getReviewBatchCopy(s.BID); sess != nil {
		return len(sess.IDs)
	}
	return 0
}

// batchPagerAction merges the current page's submitted checks against the exact
// ids that page rendered, then moves the offset.
func (a *app) batchPagerAction(s *page, r *ext.UIRequest, t tr) string {
	st, done := a.readWithLedgers(store.LedgerDomainProposals, store.LedgerDomainApplied)
	defer done()
	candidates := batchCandidates(reviewGroupsClassify(st))
	if a.mergeCurrentBatchPage(s, r.Multi(reviewIDsField), candidates) == nil {
		return expiredSelection(s, t)
	}
	s.Sub = fmt.Sprint(pageOffsetAfter(s.Sub, len(candidates), reviewBatchPageSize, pagerDirection(r.Action, "review:batch")))
	return ""
}

func expiredSelection(s *page, t tr) string {
	s.Batch, s.BID, s.TID, s.BatchAct = "", "", "", ""
	s.Show, s.Sub = reviewGroupNormal, fmt.Sprint(parseOffset(s.BaseSub))
	return t.s("勾选已失效，请重新勾选。", "Selection expired; please select again.")
}

// Only replace checks for the exact page rendered. A cancelled or evicted
// session cannot be reconstructed from a stale form. Merge, detect drift and
// copy the result under one lock.
func (a *app) mergeCurrentBatchPage(s *page, submitted []string, candidates []*store.Proposal) *reviewBatchSession {
	key := fmt.Sprint(parseOffset(s.Sub))
	hash := candidateHash(candidates)
	selected := map[string]bool{}
	for _, id := range submitted {
		selected[id] = true
	}
	return a.updateReviewBatch(s.BID, func(live *reviewBatchSession) {
		pageIDs := live.Pages[key]
		pageSet := map[string]bool{}
		for _, id := range pageIDs {
			pageSet[id] = true
		}
		kept := make([]string, 0, len(live.IDs))
		for _, id := range live.IDs {
			if !pageSet[id] {
				kept = append(kept, id)
			}
		}
		for _, id := range pageIDs {
			if selected[id] {
				kept = append(kept, id)
			}
		}
		live.IDs = uniqueIDs(kept)
		live.QueueDrifted = live.QueueDrifted || live.CandidateHash != hash
	})
}

// startBatchConfirm validates the submitted multichoice set, merges the exact
// rendered page, captures SHA-256 fingerprints and creates an immutable
// one-shot confirm ticket.
func (a *app) startBatchConfirm(s *page, r *ext.UIRequest, act string, t tr) (string, bool, error) {
	st, done := a.readWithLedgers(store.LedgerDomainProposals, store.LedgerDomainApplied)
	defer done()
	g := reviewGroupsClassify(st)
	ids := r.Multi(reviewIDsField)
	if ids == nil {
		// Missing or malformed input must not add any checks.
		ids = parseMultiChoiceIDs(r.Values[reviewIDsField])
	}
	sess := a.mergeCurrentBatchPage(s, ids, batchCandidates(g))
	if sess == nil || len(sess.Pages[fmt.Sprint(parseOffset(s.Sub))]) == 0 {
		return expiredSelection(s, t), true, nil
	}
	if len(sess.IDs) == 0 {
		return t.s("请先勾选至少一条建议；空选择不会执行。", "Select at least one suggestion; an empty selection does nothing."), true, nil
	}
	action := reviewBatchAccept
	if act == reviewBatchRejectOp {
		action = reviewBatchReject
	}
	specs := make([]curate.BatchSpec, 0, len(sess.IDs))
	for _, id := range sess.IDs {
		p := st.Proposal(id)
		if !batchCandidate(p) {
			// Keep stale checks visible, but never issue an executable fingerprint.
			specs = append(specs, curate.BatchSpec{ID: id})
			continue
		}
		specs = append(specs, curate.BatchSpec{ID: id, Fingerprint: curate.ProposalFingerprint(p)})
	}
	// Every checked id is captured; the confirmation page separates ready rows
	// from gone/changed/blocked ones and apply classifies the real landing state.
	// Cancellation may have won while we built the specs. Check membership
	// and publish the ticket together so an expired form cannot create one.
	a.reviewBatchMu.Lock()
	defer a.reviewBatchMu.Unlock()
	if a.reviewBatch[sess.ID] == nil {
		return expiredSelection(s, t), true, nil
	}
	delete(a.reviewTickets, s.TID)
	s.TID = a.putReviewTicketLocked(&reviewConfirmTicket{Action: action, Specs: specs, Drift: sess.QueueDrifted})
	s.BatchAct = action
	s.Batch, s.Sub = reviewBatchConfirm, "0"
	return "", true, nil
}

// applyBatch consumes the one-shot ticket and runs the atomic fingerprint+decide
// batch in curate. Outcomes are classified by the real landing status, so
// held/blocked/shadow items are never counted as applied.
func (a *app) applyBatch(ctx context.Context, s *page, t tr) (string, bool, error) {
	action := s.BatchAct
	if action != reviewBatchReject {
		action = reviewBatchAccept
	}
	// Consume first: a duplicate or replayed apply with the same ticket is
	// rejected even if the first call is still running.
	tk := a.consumeReviewTicket(s.TID)
	if tk == nil || len(tk.Specs) == 0 {
		return t.s("核对快照已失效或已使用，请返回重新勾选。", "The review snapshot expired or was already used; select again."), true, nil
	}
	if ticketExpired(tk) {
		return t.s("核对快照已超过有效期，请返回重新勾选。", "The review snapshot is too old; go back and select again."), true, nil
	}
	if tk.Action != action || s.BatchAct != action {
		return t.s("操作类型不一致，请重新核对。", "The action changed; review again."), true, nil
	}
	results := a.c.DecideBatch(ctx, action, tk.Specs)
	fb := &reviewFeedback{Action: action}
	for _, res := range results {
		switch res.Outcome {
		case curate.BatchApplied:
			fb.Applied++
		case curate.BatchGone, curate.BatchChanged, curate.BatchDecided:
			fb.Stale++
			fb.Lines = append(fb.Lines, t.f("%s 跳过（%s）", "%s skipped (%s)", res.ID, batchOutcomeReason(t, res.Outcome, res.Message)))
		case curate.BatchBlocked:
			fb.Blocked++
			fb.Lines = append(fb.Lines, t.f("%s 未生效：%s", "%s not applied: %s", res.ID, clipRunes(res.Message, 300)))
		default:
			fb.Failed++
			fb.Lines = append(fb.Lines, t.f("%s 失败：%s", "%s failed: %s", res.ID, clipRunes(res.Message, 300)))
		}
	}
	// Return to the source group/offset and show the structured result.
	s.Show = reviewGroupNormal
	s.Sub = s.BaseSub
	if sess := a.getReviewBatchCopy(s.BID); sess != nil {
		s.Show = normalizeGroup(sess.SourceGroup)
		if sess.SourceSub != "" {
			s.Sub = sess.SourceSub
		}
	}
	s.FB = a.putReviewFeedback(fb)
	a.dropReviewBatch(s.BID)
	s.Batch, s.BID, s.TID, s.BatchAct, s.BaseSub = "", "", "", "", ""
	var toast string
	if action == reviewBatchAccept {
		toast = t.f("已应用 %d 条；跳过 %d 条；受阻 %d 条；失败 %d 条。",
			"Applied %d; skipped %d; blocked %d; failed %d.", fb.Applied, fb.Stale, fb.Blocked, fb.Failed)
	} else {
		toast = t.f("已忽略 %d 条；跳过 %d 条；受阻 %d 条；失败 %d 条。",
			"Dismissed %d; skipped %d; blocked %d; failed %d.", fb.Applied, fb.Stale, fb.Blocked, fb.Failed)
	}
	return toast, true, nil
}

func batchOutcomeReason(t tr, outcome curate.BatchOutcome, msg string) string {
	switch outcome {
	case curate.BatchChanged:
		return t.s("内容或状态已变化", "content or status changed")
	case curate.BatchDecided:
		return t.s("已被其他操作处理", "already decided elsewhere")
	case curate.BatchBlocked:
		if msg != "" {
			return msg
		}
		return t.s("受阻或挂起", "blocked or held")
	default:
		return t.s("已不存在", "gone")
	}
}

// currentGroups reads a fresh snapshot for pager math.
func (a *app) currentGroups() reviewGroups {
	st, done := a.readWithLedgers(store.LedgerDomainProposals, store.LedgerDomainApplied)
	defer done()
	return reviewGroupsClassify(st)
}

// isReviewBrowseAction reports read-only review actions that must stay usable
// while a curation run holds the store lock.
func isReviewBrowseAction(act string) bool {
	if act == reviewGroupAction || strings.HasPrefix(act, reviewGroupAction+":") ||
		act == reviewBatchOpen || act == reviewBatchReview || act == reviewBatchRejectOp ||
		act == reviewBatchBack || act == reviewBatchCancel ||
		act == "open:review:all" || act == "open:review:more" ||
		isPagerAction(act, "review") || isPagerAction(act, "review:batch") ||
		isPagerAction(act, "review:confirm") {
		return true
	}
	return false
}
