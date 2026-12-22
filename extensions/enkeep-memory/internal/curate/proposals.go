package curate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Proposal kinds, their risk, and whether they write to the knowledge base.
var ProposalKinds = map[string]struct {
	Risk  string
	Title string
	KB    bool
}{
	"pin_fact":          {"medium", "记成已确认的事实", true},
	"pin_practice":      {"medium", "记成做事方式", true},
	"pin_knowledge":     {"medium", "记成知识", true},
	"mail_downgrade":    {"low", "营销 / 订阅邮件降级", true},
	"remove_alias":      {"low", "删掉不像名字的别名", true},
	"remove_members":    {"medium", "项目成员瘦身", true},
	"project_pause":     {"high", "项目长期没动静，改成暂停", true},
	"not_a_person":      {"high", "这不是一个人", true},
	"owner_as_person":   {"high", "这个人其实是你", true},
	"item_conflict":     {"medium", "两条说法矛盾", false},
	"graph_conflict":    {"medium", "关系矛盾", false},
	"graph_merge":       {"medium", "可能是同一个", false},
	"portrait_fact":     {"low", "确认画像事实或历史假设", false},
	"guardrail_new":     {"low", "确认新的防误读边界", false},
	"rule_promote_hard": {"medium", "规则升级为硬红线", false},
	"rule_reconcile":    {"medium", "规则合并或反例降级", false},
}

// HighLeverageWeeklyCap bounds the weekly curated confirmation queue for the 4 high-leverage Tier 2 kinds.
const HighLeverageWeeklyCap = 5

// HighLeverageProposalKinds are the four Tier 2 confirmation kinds surfaced to the user for quick sign-off.
var HighLeverageProposalKinds = []string{
	"portrait_fact",
	"guardrail_new",
	"rule_promote_hard",
	"rule_reconcile",
}

// IsHighLeverageKind reports whether kind is one of the 4 v0.5 Tier 2 high-leverage confirmation kinds.
func IsHighLeverageKind(kind string) bool {
	return slices.Contains(HighLeverageProposalKinds, kind)
}

// Change is what a proposal does when accepted.
type Change struct {
	Update  *wire.KBUpdateParams `json:"update,omitempty"`
	PinLine string               `json:"pin_line,omitempty"` // pin_*: the line appended to the entity's confirmed facts
	From    string               `json:"from,omitempty"`     // graph_merge
	Into    string               `json:"into,omitempty"`
	IDs     []string             `json:"ids,omitempty"` // conflicts: the items or assertions to choose among
	// Profile is person_card's: the person's profile written with Update's kind and id (profiles.go).
	Profile *kbsrc.PersonProfile `json:"profile,omitempty"`
	// v0.5 Tier 2 high-leverage confirmation fields (portrait_fact, guardrail_new, rule_promote_hard, rule_reconcile).
	RuleID     string   `json:"rule_id,omitempty"`
	MergeRules []string `json:"merge_rules,omitempty"`
	TargetText string   `json:"target_text,omitempty"`
	EntryID    string   `json:"entry_id,omitempty"`
	Action     string   `json:"action,omitempty"` // confirm | promote_hard | sharpen | merge | demote
}

func (c *Curator) propose(kind, title, detail, target string, ch Change, items []string, ev []store.Evidence, needs string) *store.Proposal {
	spec := ProposalKinds[kind]
	raw, _ := json.Marshal(ch)
	key := hash(kind, target, string(raw))[:16]
	for _, p := range c.St.S.Proposals {
		if p.Key == key {
			if (p.Status == "accepted" || p.Status == "auto") && c.outgoingChanged(target, ch.Profile) {
				break // a privacy-release migration needs a new proposal, not the old accepted hash
			}
			return p // the same proposal is never made twice, whatever became of the first
		}
	}
	c.St.MutateProposals()
	c.St.S.NextProp++
	p := &store.Proposal{ID: fmt.Sprintf("K-%04d", c.St.S.NextProp), Kind: kind, Risk: spec.Risk, Title: title, Detail: detail,
		Target: target, Change: raw, Items: items, Evidence: ev, Key: key, Status: "pending", Created: c.today(),
		Shadow: c.Config().Shadow(c.St.S.Installed, c.now())}
	if needs != "" {
		p.Status, p.Needs = "blocked", needs
	}
	c.St.S.Proposals = append(c.St.S.Proposals, p)
	return p
}

// outgoingChanged says whether the profile actually left on the hub by an accepted write differs from the payload now
// allowed. The stored full Change can be identical while the privacy filter changed what may actually be written.
func (c *Curator) outgoingChanged(target string, now *kbsrc.PersonProfile) bool {
	last := c.lastProfile(target)
	if last == nil {
		return now != nil && !now.Empty()
	}
	a, _ := json.Marshal(last)
	b, _ := json.Marshal(outgoingProfile(now))
	return string(a) != string(b)
}

func (c *Curator) proposeMailDowngrade(u *Unit, category string) {
	if u.Meta.Relevance <= 10 {
		return
	}
	rel := 5
	lock := false
	c.propose("mail_downgrade", "「"+u.Meta.Name+"」是"+map[string]string{"marketing": "营销邮件", "newsletter": "订阅邮件"}[category],
		fmt.Sprintf("相关性 %d → %d，不锁定（hub 以后还能改）", u.Meta.Relevance, rel), u.Ref,
		Change{Update: &wire.KBUpdateParams{Kind: "chats", ID: u.Meta.ID, Relevance: &rel, Lock: &lock}}, nil, nil, "")
}

func (c *Curator) proposeGraphConflict(b *graph.Builder, id string) {
	a := b.G.Assertions[id]
	var ids []string
	var ev []store.Evidence
	for _, o := range b.G.Assertions {
		if o.S == a.S && o.P == a.P && o.Status == "candidate" && o.ValidFrom == a.ValidFrom {
			ids = append(ids, o.ID)
			ev = append(ev, o.Evidence...)
		}
	}
	sort.Strings(ids)
	if len(ids) < 2 {
		return
	}
	c.propose("graph_conflict", fmt.Sprintf("「%s」%s 同一天有 %d 种说法", nodeName(b.G, a.S), a.P, len(ids)), "选一条为准，或都不对",
		"graph/"+a.S, Change{IDs: ids}, nil, ev, "")
}

func nodeName(g *store.Graph, id string) string {
	if n := g.Nodes[g.Resolve(id)]; n != nil {
		return n.Name
	}
	return id
}

// expire: a proposal shown and left alone for proposal_expiry_days lapses, and nothing changes (the clock starts
// when it was first shown, so nothing lapses unseen). person_card uses in-place replacement when a newer card
// arrives and never silently expires while no replacement card exists.
func (c *Curator) expire() int {
	cut := addDays(c.today(), -c.Config().ProposalExpiryDays)
	needMutate := false
	for _, p := range c.St.S.Proposals {
		if p.Kind != "person_card" && (p.Status == "pending" || p.Status == "later") && p.Shown != "" && p.Shown <= cut {
			needMutate = true
			break
		}
	}
	if !needMutate {
		return 0
	}
	n := 0
	for _, p := range c.St.MutateProposals() {
		if p.Kind == "person_card" {
			continue
		}
		if (p.Status == "pending" || p.Status == "later") && p.Shown != "" && p.Shown <= cut {
			p.Status, p.Decided = "expired", c.today()
			n++
		}
	}
	return n
}

// MarkShown starts the expiry clock of proposals a page displayed.
func (c *Curator) MarkShown(ids []string) {
	if len(ids) == 0 || c.DailyInFlight() {
		return
	}
	c.St.Lock()
	defer c.St.Unlock()
	c.markShownLocked(ids)
}

// TryMarkShown starts the expiry clock of displayed proposals if the store lock is immediately available,
// without waiting on a run in progress.
func (c *Curator) TryMarkShown(ids []string) bool {
	if len(ids) == 0 {
		return true
	}
	if c.DailyInFlight() || !c.St.TryLock() {
		return false // kept for after the run
	}
	defer c.St.Unlock()
	c.markShownLocked(ids)
	return true
}

func (c *Curator) markShownLocked(ids []string) {
	releaseLedgers, lerr := c.holdLedgers(store.LedgerDomainProposals)
	if lerr != nil {
		return
	}
	defer releaseLedgers()
	want := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		want[id] = struct{}{}
	}
	needMutate := false
	for _, p := range c.St.S.Proposals {
		if _, ok := want[p.ID]; ok && p.Shown == "" {
			needMutate = true
			break
		}
	}
	if !needMutate {
		return
	}
	today := c.today()
	changed := false
	for _, p := range c.St.MutateProposals() {
		if _, ok := want[p.ID]; ok && p.Shown == "" {
			p.Shown = today
			changed = true
		}
	}
	if changed {
		_ = c.St.Save()
	}
}

// Decide records the user's answer: accept, reject, later, right / wrong (a verdict in shadow mode, or a spot
// check), keep:<id> (conflicts), or edit with a new wording for a pin.
func (c *Curator) Decide(ctx context.Context, id, action, value string) (string, error) {
	c.St.Lock()
	defer c.St.Unlock()
	if c.DailyInFlight() {
		// The daily pass's transaction keeps the state off the disk until its commit: a decision now could be lost.
		return "", ErrBusy
	}
	releaseLedgers, lerr := c.holdLedgers(store.LedgerDomainProposals, store.LedgerDomainApplied, store.LedgerDomainGraph, store.LedgerDomainCorrections)
	if lerr != nil {
		return "", lerr
	}
	defer releaseLedgers()
	return c.decideLocked(ctx, id, action, value)
}

var errPendingWrite = errors.New("知识库写入尚未完成，请等待恢复后再操作")

// Check before editing the proposal or recording a decision, under the store lock.
// A failed update may already have reached the hub. Only an unchanged accept
// can retry it, and a different write must leave the recorded fields alone.
func (c *Curator) checkDecisionWAL(p *store.Proposal, action string) error {
	if action != "accept" && action != "edit" && !strings.HasPrefix(action, "keep:") {
		w, err := c.St.ReadProposalWAL(p.ID)
		if w != nil {
			return errPendingWrite
		}
		return err
	}
	pending, err := c.St.PendingProposalWALs()
	if err != nil || len(pending) == 0 {
		return err
	}
	return c.checkProposalWrites(p, action, pending)
}

func (c *Curator) checkProposalWrites(p *store.Proposal, action string, pending []*store.ProposalWAL) error {
	var ch Change
	if err := json.Unmarshal(p.Change, &ch); err != nil {
		return err
	}
	var fields []string
	if ch.Update != nil {
		fields = touched(*ch.Update)
		if ch.PinLine != "" || action == "edit" {
			fields = append(fields, "pinned")
		}
		if ch.Profile != nil {
			fields = append(fields, "profile")
		}
	}
	for _, w := range pending {
		if w.Proposal != p.ID {
			if ch.Update == nil || w.Applied.Entity != ch.Update.Kind+"/"+ch.Update.ID {
				continue
			}
			if err := checkWriteFields(w.Applied, fields); err != nil {
				return err
			}
			continue
		}
		if action != "accept" || proposalFingerprintParts(p) != proposalFingerprintParts(w.ProposalState) {
			return errPendingWrite
		}
		// Older versions could commit a later write while this WAL was pending.
		// Applied IDs reserve their sequence before kb.update, even on failure.
		for _, a := range c.St.S.Applied {
			if a.Entity != w.Applied.Entity {
				continue
			}
			n, err := strconv.Atoi(strings.TrimPrefix(a.ID, "A-"))
			if err != nil || n <= w.NextApplied {
				continue
			}
			if err := checkWriteFields(a, fields); err != nil {
				return err
			}
		}
	}
	return nil
}

// Before records the fields captured by prepareWrite or writeProfile, including absent values.
func checkWriteFields(a *store.Applied, fields []string) error {
	var before map[string]json.RawMessage
	if err := json.Unmarshal(a.Before, &before); err != nil {
		return err
	}
	for _, field := range fields {
		if _, ok := before[field]; ok {
			return fmt.Errorf("与 %s 的写入冲突，%w", a.Proposal, errPendingWrite)
		}
	}
	return nil
}

// decideLocked is Decide's body with the store lock held. DecideBatch calls it
// inside one lock that covers the state/fingerprint check and the decision, so a
// concurrent Decide cannot land between the check and the write (TOCTOU).
func (c *Curator) decideLocked(ctx context.Context, id, action, value string) (string, error) {
	p := c.St.S.Proposal(id)
	if p == nil {
		return "", fmt.Errorf("没有 %s", id)
	}
	// A detail page may predate a decision in another window. Check before
	// any mutation, including a rejection, deferral or shadow verdict.
	if p.Status != "pending" && p.Status != "later" {
		return "", fmt.Errorf("%s 已经是「%s」，无法再次决定，请刷新列表", id, p.Status)
	}
	if err := c.checkDecisionWAL(p, action); err != nil {
		return "", err
	}
	c.St.MutateProposals()
	p = c.St.S.Proposal(id)
	var msg string
	checkpoint := false
	switch {
	case action == "right" || action == "wrong":
		p.Verdict = action
		if action == "wrong" {
			c.evaluateAutoApplyBreaker(p.Kind)
		}
		msg = "记下了"
	case action == "later":
		p.Status = "later"
		msg = "稍后再看"
	case action == "reject":
		p.Status, p.Decided = "rejected", c.today()
		if p.Shadow && p.Verdict == "" {
			p.Verdict = "wrong"
		}
		c.rejectHighLeverage(p)
		msg = "不改"
	case action == "accept" || action == "edit" || strings.HasPrefix(action, "keep:"):
		if p.Shadow && ProposalKinds[p.Kind].KB {
			p.Verdict = "right"
			msg = "影子期：记成判对，不写知识库"
			break
		}
		if action == "edit" {
			var ch Change
			_ = json.Unmarshal(p.Change, &ch)
			if IsHighLeverageKind(p.Kind) {
				ch.TargetText = strings.TrimSpace(value)
			} else {
				ch.PinLine = strings.TrimSpace(value)
			}
			original := p.Change
			p.Change, _ = json.Marshal(ch)
			// Save the edited, still undecided text before creating its WAL. A
			// restart can then use the same strict fingerprint check as a retry.
			if ch.Update != nil {
				if err := c.St.Save(); err != nil {
					p.Change = original
					return "", err
				}
			}
		}
		var err error
		msg, err = c.apply(ctx, p, action, false, "manual", true)
		var conflict *kbsrc.Conflict
		if errors.As(err, &conflict) {
			return conflict.Error() + "。已记下，交给你决定", c.checkpointProposal(p)
		}
		if err != nil {
			return "", err
		}
		checkpoint = true
	default:
		return "", fmt.Errorf("不认识的操作 %q", action)
	}
	if checkpoint {
		return msg, c.checkpointProposal(p)
	}
	return msg, c.St.Save()
}

// proposalFingerprintParts is the content the batch confirmation pins. Key is only
// assigned at creation and is not recomputed when Change is edited, so it cannot
// detect an edit; the fingerprint hashes the real Kind/Target/Change plus the
// expected status. A concurrent Decide that changes the status therefore changes
// the fingerprint too.
func proposalFingerprintParts(p *store.Proposal) string {
	return strings.Join([]string{p.Kind, p.Target, string(p.Change), p.Status}, "\x1f")
}

// ProposalFingerprint returns the SHA-256 content fingerprint used by the batch
// confirmation snapshot.
func ProposalFingerprint(p *store.Proposal) string {
	if p == nil {
		return ""
	}
	sum := sha256.Sum256([]byte(proposalFingerprintParts(p)))
	return hex.EncodeToString(sum[:])
}

// BatchExcludedReason is shared by the picker, confirmation and locked write.
// Only ordinary pending pins and mail updates have a batch review presentation.
// New kinds, deletions, merges and conflicts require individual review.
func BatchExcludedReason(p *store.Proposal) string {
	if p == nil || p.Status != "pending" || p.Needs != "" || p.Risk == "high" || IsHighLeverageKind(p.Kind) {
		return "state"
	}
	if p.Shadow && ProposalKinds[p.Kind].KB {
		return "shadow"
	}
	switch p.Kind {
	case "pin_fact", "pin_practice", "pin_knowledge", "mail_downgrade":
	default:
		return "complex"
	}
	var ch Change
	if len(p.Change) > 0 && json.Unmarshal(p.Change, &ch) != nil {
		return "invalid"
	}
	if len(ch.IDs) > 0 {
		return "conflict"
	}
	if u := ch.Update; u != nil && (len(u.RemoveAliases)+len(u.RemovePeople)+len(u.RemoveChats)+len(u.RemoveProjects) > 0 || u.MergeInto != "" || u.Profile != nil) {
		return "complex"
	}
	return ""
}

// BatchOutcome is the verified landing state of one batch item.
type BatchOutcome string

const (
	BatchApplied BatchOutcome = "applied" // the decision really landed (accepted/rejected)
	BatchGone    BatchOutcome = "gone"    // the proposal no longer exists
	BatchChanged BatchOutcome = "changed" // Kind/Target/Change/status moved after confirmation
	BatchDecided BatchOutcome = "decided" // another path already decided it
	BatchBlocked BatchOutcome = "blocked" // held/blocked/shadow: not applied, reason kept
	BatchFailed  BatchOutcome = "failed"  // the decide call returned an error
)

// BatchSpec is one confirmed item: its id and the fingerprint captured on the
// confirmation page.
type BatchSpec struct {
	ID          string
	Fingerprint string
}

// BatchItemResult is one item's verified outcome.
type BatchItemResult struct {
	ID      string
	Outcome BatchOutcome
	Message string
}

// DecideBatch checks fingerprint/status and performs the decision for each item
// inside one store lock per item, so the check and the write cannot be split by a
// concurrent Decide. It re-reads the status after Decide because a conflict or a
// profile read-back failure is returned as a non-error message while the proposal
// is moved to held/blocked; such an item is reported blocked, never applied.
func (c *Curator) DecideBatch(ctx context.Context, action string, specs []BatchSpec) []BatchItemResult {
	results := make([]BatchItemResult, 0, len(specs))
	for _, spec := range specs {
		c.St.Lock()
		if c.DailyInFlight() {
			c.St.Unlock()
			results = append(results, BatchItemResult{ID: spec.ID, Outcome: BatchBlocked, Message: ErrBusy.Error()})
			continue
		}
		releaseLedgers, lerr := c.holdLedgers(store.LedgerDomainProposals, store.LedgerDomainApplied, store.LedgerDomainGraph, store.LedgerDomainCorrections)
		if lerr != nil {
			c.St.Unlock()
			results = append(results, BatchItemResult{ID: spec.ID, Outcome: BatchBlocked, Message: lerr.Error()})
			continue
		}
		p := c.St.S.Proposal(spec.ID)
		if p == nil {
			releaseLedgers()
			c.St.Unlock()
			results = append(results, BatchItemResult{ID: spec.ID, Outcome: BatchGone, Message: "proposal no longer exists"})
			continue
		}
		if spec.Fingerprint == "" {
			// A confirmation snapshot without a content fingerprint cannot be
			// trusted: reject it and ask for a fresh selection (P1-1).
			releaseLedgers()
			c.St.Unlock()
			results = append(results, BatchItemResult{ID: spec.ID, Outcome: BatchChanged, Message: "confirmation fingerprint missing; select again"})
			continue
		}
		if fp := ProposalFingerprint(p); fp != spec.Fingerprint {
			releaseLedgers()
			c.St.Unlock()
			results = append(results, BatchItemResult{ID: spec.ID, Outcome: BatchChanged, Message: "content or status changed"})
			continue
		}
		if reason := BatchExcludedReason(p); reason != "" {
			outcome := BatchChanged
			if p.Status != "pending" {
				outcome = BatchDecided
			} else if reason == "shadow" || p.Needs != "" {
				outcome = BatchBlocked
				if p.Needs != "" {
					reason = p.Needs
				}
			}
			releaseLedgers()
			c.St.Unlock()
			results = append(results, BatchItemResult{ID: spec.ID, Outcome: outcome, Message: reason})
			continue
		}
		if action != "accept" && action != "reject" {
			releaseLedgers()
			c.St.Unlock()
			results = append(results, BatchItemResult{ID: spec.ID, Outcome: BatchFailed, Message: "unsupported batch action"})
			continue
		}
		msg, derr := c.decideLocked(ctx, spec.ID, action, "")
		// MutateProposals may have cloned the published snapshot. Only the
		// current store object reflects the decision and its failure reason.
		p = c.St.S.Proposal(spec.ID)
		finalStatus := p.Status
		needs := p.Needs
		releaseLedgers()
		c.St.Unlock()

		switch {
		case errors.Is(derr, errPendingWrite) || finalStatus == "held" || finalStatus == "blocked":
			// A write conflict is returned as an error while the proposal is left
			// held; a profile read-back failure is a non-error message and blocked.
			reason := needs
			if reason == "" {
				reason = msg
			}
			if reason == "" && derr != nil {
				reason = derr.Error()
			}
			results = append(results, BatchItemResult{ID: spec.ID, Outcome: BatchBlocked, Message: reason})
		case derr != nil:
			results = append(results, BatchItemResult{ID: spec.ID, Outcome: BatchFailed, Message: derr.Error()})
		case action == "accept" && finalStatus != "accepted":
			results = append(results, BatchItemResult{ID: spec.ID, Outcome: BatchBlocked, Message: msg})
		case action == "reject" && finalStatus != "rejected":
			results = append(results, BatchItemResult{ID: spec.ID, Outcome: BatchBlocked, Message: msg})
		default:
			results = append(results, BatchItemResult{ID: spec.ID, Outcome: BatchApplied, Message: msg})
		}
	}
	return results
}

// checkpointProposal makes an application durable before clearing its write-ahead record. Call it with the lock held.
func (c *Curator) checkpointProposal(p *store.Proposal) error {
	if err := c.St.Save(); err != nil {
		return err
	}
	return c.St.CompleteProposalWAL(p.ID)
}

// apply carries out a proposal: a write to the knowledge base with a snapshot of what it replaces, or a change to
// the curator's own items and graph. durable is false only for a dry weekly pass backed by a recording source.
func (c *Curator) apply(ctx context.Context, p *store.Proposal, action string, auto bool, run string, durable bool) (string, error) {
	var ch Change
	if err := json.Unmarshal(p.Change, &ch); err != nil {
		return "", err
	}
	if p.Needs != "" {
		return "", fmt.Errorf("要等 hub 支持 %s", p.Needs)
	}
	status := "accepted"
	if auto {
		status = "auto"
	}
	switch p.Kind {
	case "item_conflict":
		releaseItems, ierr := c.St.AcquireItems()
		if ierr != nil {
			return "", ierr
		}
		defer releaseItems()
		items := c.St.MutateItems()
		keep := strings.TrimPrefix(action, "keep:")
		for _, id := range ch.IDs {
			if it := items[id]; it != nil && id != keep {
				it.Status = "superseded"
			} else if it != nil {
				it.Status = "active"
				it.Pinned = true
			}
		}
	case "graph_conflict":
		g := c.St.MutateGraph()
		keep := strings.TrimPrefix(action, "keep:")
		for _, id := range ch.IDs {
			if a := g.Assertions[id]; a != nil {
				if id == keep {
					a.Status, a.Source = "active", "user"
				} else {
					a.Status = "rejected"
				}
			}
		}
		g.BumpRev()
	case "graph_merge":
		b := &graph.Builder{G: c.St.MutateGraph(), Today: c.today()}
		if err := b.Merge(ch.From, ch.Into, p.ID); err != nil {
			return "", err
		}
		c.St.S.NextApplied++
		a := &store.Applied{ID: fmt.Sprintf("A-%04d", c.St.S.NextApplied), Proposal: p.ID, Run: run, At: c.now().UTC().Format(time.RFC3339),
			Kind: "graph_merge", Entity: "graph/" + ch.From}
		c.St.S.Applied = append(c.St.S.Applied, a)
		p.ApplyLog = a.ID
	case "person_card":
		if ch.Profile == nil {
			return "", errors.New("提议里没有画像（旧的摘要写法，hub 不收）")
		}
		msg, err := c.applyProfile(ctx, p, ch, auto, run, durable)
		if err != nil {
			return "", err
		}
		if msg != "" {
			return msg, nil // not kept by the hub: blocked again
		}
	case "portrait_fact", "guardrail_new", "rule_promote_hard", "rule_reconcile":
		// These rewrite entries named in the change and the ones they rest on: every entry has to be at hand.
		if err := c.St.EnsureColdFor(); err != nil {
			return "", err
		}
		if err := c.applyHighLeverage(p, ch, run, durable); err != nil {
			return "", err
		}
	default:
		if ch.Update == nil {
			return "", errors.New("提议里没有要写的内容")
		}
		id, err := c.write(ctx, p, ch, auto, run, durable)
		if err != nil {
			return "", err
		}
		p.ApplyLog = id
		if len(p.Items) > 0 {
			releaseItems, ierr := c.St.AcquireItems()
			if ierr != nil {
				return "", ierr
			}
			defer releaseItems()
			items := c.St.MutateItems()
			for _, iid := range p.Items {
				if it := items[iid]; it != nil {
					it.Pinned = true
				}
			}
		}
	}
	p.Status, p.Decided = status, c.today()
	return "已合入", nil
}

func touched(u wire.KBUpdateParams) []string { return kbsrc.Fields(u) }

// TouchedFields is the exported field list a write would change, for UI summaries.
func TouchedFields(u wire.KBUpdateParams) []string { return kbsrc.Fields(u) }

func pick(meta json.RawMessage, fields []string) map[string]any {
	all := map[string]any{}
	_ = json.Unmarshal(meta, &all)
	out := map[string]any{}
	for _, f := range fields {
		out[f] = all[f]
	}
	return out
}

func (c *Curator) prepareWrite(ctx context.Context, p *store.Proposal, ch Change, auto bool, run string, durable bool) (*store.ProposalWAL, error) {
	up := *ch.Update
	var cur wire.KBDetail
	haveCur := false
	if ch.PinLine != "" {
		var err error
		cur, err = c.Src.Get(ctx, up.Kind, up.ID)
		if err != nil {
			return nil, fmt.Errorf("读 %s/%s：%w", up.Kind, up.ID, err)
		}
		haveCur = true
		old := kbsrc.DecodeMeta(cur).Pinned
		next := old
		if !strings.Contains(old, ch.PinLine) {
			next = strings.TrimSpace(strings.TrimSpace(old) + "\n" + ch.PinLine)
		}
		up.Pinned = &next
	}
	if auto {
		f := false
		up.Lock = &f // what the curator did on its own is a suggestion the hub's pipeline may replace
	}
	// The lines the value rests on, so the entity shows where the curator's write came from.
	for _, e := range p.Evidence {
		kind, id, _ := strings.Cut(e.Chat, "/")
		if kind == "chats" && len(up.Evidence) < 8 {
			up.Evidence = append(up.Evidence, wire.KBEvidence{Chat: id, Day: e.Day, N: e.N})
		}
	}
	if !haveCur {
		var err error
		cur, err = c.Src.Get(ctx, up.Kind, up.ID)
		if err != nil {
			return nil, fmt.Errorf("读 %s/%s：%w", up.Kind, up.ID, err)
		}
	}
	fields := touched(up)
	before := pick(cur.Meta, fields)
	free := map[string]bool{} // fields nobody held before this write: undo hands them back
	for _, f := range fields {
		free[f] = !c.holds(up.Kind+"/"+up.ID, f)
	}
	bj, _ := json.Marshal(before)
	uj, _ := json.Marshal(up)
	fj, _ := json.Marshal(free)
	next := c.St.S.NextApplied
	if durable {
		pending, err := c.St.PendingProposalWALs()
		if err != nil {
			return nil, err
		}
		for _, w := range pending {
			if w.NextApplied > next {
				next = w.NextApplied
			}
		}
	}
	next++
	status := "accepted"
	if auto {
		status = "auto"
	}
	proposal := *p
	w := &store.ProposalWAL{Proposal: p.ID, ProposalState: &proposal, Status: status, NextProp: c.St.S.NextProp, NextApplied: next, Applied: &store.Applied{
		ID: fmt.Sprintf("A-%04d", next), Proposal: p.ID, Run: run, At: c.now().UTC().Format(time.RFC3339),
		Kind: p.Kind, Entity: up.Kind + "/" + up.ID, Before: bj, Update: uj, Free: fj,
	}}
	if durable {
		if err := c.St.WriteProposalWAL(w); err != nil {
			return nil, err
		}
	}
	return w, nil
}

func (c *Curator) write(ctx context.Context, p *store.Proposal, ch Change, auto bool, run string, durable bool) (string, error) {
	var w *store.ProposalWAL
	var err error
	if durable {
		w, err = c.St.ReadProposalWAL(p.ID)
		if err != nil {
			return "", err
		}
	}
	if w == nil {
		w, err = c.prepareWrite(ctx, p, ch, auto, run, durable)
		if err != nil {
			return "", err
		}
	}
	var up wire.KBUpdateParams
	if err := json.Unmarshal(w.Applied.Update, &up); err != nil {
		return "", err
	}
	// Replaying the recorded update is safe; its returned before-image may describe the first write, so the WAL's
	// original before-image remains authoritative for undo. A dry pass keeps the recording source's old response.
	updateBefore, err := c.Src.Update(ctx, up)
	var conflict *kbsrc.Conflict
	if errors.As(err, &conflict) {
		// A question for the user, not an error to retry: the proposal says who holds what.
		p.Status, p.Needs = "held", conflict.Error()
		return "", conflict
	}
	if err != nil {
		return "", err
	}
	if !durable {
		bj, _ := json.Marshal(updateBefore)
		w.Applied.Before = bj
	}
	after := map[string]any{}
	if d, err := c.Src.Get(ctx, up.Kind, up.ID); err == nil {
		after = pick(d.Meta, touched(up))
	}
	aj, _ := json.Marshal(after)
	a := w.Applied
	a.After = aj
	a.StateSum = hash(string(aj))
	if w.NextApplied > c.St.S.NextApplied {
		c.St.S.NextApplied = w.NextApplied
	}
	c.St.S.Applied = append(c.St.S.Applied, a)
	return a.ID, nil
}

// holds says whether an earlier write of the curator (with a lock, not undone) still holds a field of an entity.
func (c *Curator) holds(entity, field string) bool {
	for _, a := range c.St.S.Applied {
		if a.Entity != entity || a.Undone != "" {
			continue
		}
		var up wire.KBUpdateParams
		if json.Unmarshal(a.Update, &up) != nil || (up.Lock != nil && !*up.Lock) {
			continue
		}
		if slices.Contains(touched(up), field) {
			return true
		}
	}
	return false
}

// ErrChanged: the entity is not as the curator left it; undo would overwrite someone else's change.
var ErrChanged = errors.New("这一处在合入之后又被改过，没有覆盖")

// Undo reverses one write. It first checks that the touched fields are still what the curator wrote.
func (c *Curator) Undo(ctx context.Context, appliedID string) error {
	c.St.Lock()
	defer c.St.Unlock()
	if c.DailyInFlight() {
		// The daily pass's transaction keeps the state off the disk until its commit: a change now (and any write to
		// the hub it makes) could be lost against the state.
		return ErrBusy
	}
	releaseLedgers, lerr := c.holdLedgers(store.LedgerDomainProposals, store.LedgerDomainApplied, store.LedgerDomainGraph)
	if lerr != nil {
		return lerr
	}
	defer releaseLedgers()
	var a *store.Applied
	for _, x := range c.St.S.Applied {
		if x.ID == appliedID {
			a = x
		}
	}
	if a == nil || a.Undone != "" {
		return fmt.Errorf("没有可撤销的 %s", appliedID)
	}
	if err := c.undo(ctx, a); err != nil {
		return err
	}
	return c.St.Save()
}

// UndoRun reverses every write of a run, newest first; writes changed since are skipped and reported.
func (c *Curator) UndoRun(ctx context.Context, run string) (undone int, skipped []string, err error) {
	c.St.Lock()
	defer c.St.Unlock()
	if c.DailyInFlight() {
		// The daily pass's transaction keeps the state off the disk until its commit: a change now (and any write to
		// the hub it makes) could be lost against the state.
		return 0, nil, ErrBusy
	}
	releaseLedgers, lerr := c.holdLedgers(store.LedgerDomainProposals, store.LedgerDomainApplied, store.LedgerDomainGraph)
	if lerr != nil {
		return 0, nil, lerr
	}
	defer releaseLedgers()
	for i := len(c.St.S.Applied) - 1; i >= 0; i-- {
		a := c.St.S.Applied[i]
		if a.Run != run || a.Undone != "" {
			continue
		}
		if e := c.undo(ctx, a); e != nil {
			skipped = append(skipped, a.ID+"："+e.Error())
			continue
		}
		undone++
	}
	return undone, skipped, c.St.Save()
}

// An unfinished replacement can include the value being undone. Both undo
// paths hold the store lock through this check and the inverse write.
func (c *Curator) checkUndoWAL(entity string, fields []string) error {
	pending, err := c.St.PendingProposalWALs()
	if err != nil {
		return err
	}
	for _, w := range pending {
		if w.Applied.Entity == entity {
			if err := checkWriteFields(w.Applied, fields); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Curator) undo(ctx context.Context, a *store.Applied) error {
	c.St.MutateProposals()
	p := c.St.S.Proposal(a.Proposal)
	if a.Kind == "graph_merge" {
		var ch Change
		if p != nil {
			_ = json.Unmarshal(p.Change, &ch)
		}
		b := &graph.Builder{G: c.St.MutateGraph(), Today: c.today()}
		if err := b.Unmerge(ch.From); err != nil {
			return err
		}
	} else if a.Kind == "person_card" {
		if err := c.checkUndoWAL(a.Entity, []string{"profile"}); err != nil {
			return err
		}
		if err := c.undoProfile(ctx, a); err != nil {
			return err
		}
	} else {
		var up wire.KBUpdateParams
		if err := json.Unmarshal(a.Update, &up); err != nil {
			return err
		}
		fields := touched(up)
		if err := c.checkUndoWAL(a.Entity, fields); err != nil {
			return err
		}
		cur, err := c.Src.Get(ctx, up.Kind, up.ID)
		if err != nil {
			return err
		}
		now, _ := json.Marshal(pick(cur.Meta, fields))
		if hash(string(now)) != a.StateSum {
			return ErrChanged
		}
		// Undo is another write with the previous values (kb.update's before), handing back the fields that were free.
		before := map[string]json.RawMessage{}
		_ = json.Unmarshal(a.Before, &before)
		free := map[string]bool{}
		_ = json.Unmarshal(a.Free, &free)
		f := false
		inv := wire.KBUpdateParams{Kind: up.Kind, ID: up.ID, Lock: &f}
		unlock := func(field string) {
			if free[field] {
				inv.Unlock = append(inv.Unlock, field)
			}
		}
		if up.Pinned != nil {
			var old string
			_ = json.Unmarshal(before["pinned"], &old)
			if old == "" && free["pinned"] {
				inv.Unlock = append(inv.Unlock, "pinned") // unlocking pinned clears it
			} else {
				inv.Pinned = &old
			}
		}
		if up.Relevance != nil {
			var r float64
			_ = json.Unmarshal(before["relevance"], &r)
			ri := int(r)
			inv.Relevance = &ri
			unlock("relevance")
		}
		if up.Status != "" {
			_ = json.Unmarshal(before["status"], &inv.Status)
			unlock("status")
		}
		if len(up.RemovePeople) > 0 {
			inv.People = up.RemovePeople
			unlock("people")
		}
		if len(up.RemoveAliases) > 0 {
			inv.Aliases = up.RemoveAliases
			unlock("aliases")
		}
		if _, err := c.Src.Update(ctx, inv); err != nil {
			var conflict *kbsrc.Conflict
			if errors.As(err, &conflict) {
				return ErrChanged
			}
			return err
		}
	}
	a.Undone = c.today()
	if p != nil {
		p.Status = "undone"
		if len(p.Items) > 0 {
			releaseItems, ierr := c.St.AcquireItems()
			if ierr == nil {
				defer releaseItems()
				items := c.St.MutateItems()
				for _, iid := range p.Items {
					if it := items[iid]; it != nil {
						it.Pinned = false
					}
				}
			}
		}
	}
	c.evaluateAutoApplyBreaker(a.Kind)
	return nil
}

// Precision is, per proposal kind, the share judged right among those judged (verdicts, and accepts / rejects).
func (c *Curator) Precision() map[string][2]int {
	out := map[string][2]int{}
	for _, p := range c.St.S.Proposals {
		v := out[p.Kind]
		switch {
		case p.Verdict == "right" || p.Status == "accepted":
			v[0]++
			v[1]++
		case p.Verdict == "wrong" || p.Status == "rejected":
			v[1]++
		}
		out[p.Kind] = v
	}
	return out
}

// Recover finishes proposal writes left between kb.update and their state checkpoint. One failed record stays on
// disk for a later retry and does not stop the others. Callers log a store-level read failure; per-record failures
// are logged here.
func (c *Curator) Recover(ctx context.Context) error {
	c.St.Lock()
	defer c.St.Unlock()
	if c.DailyInFlight() {
		// The daily pass's transaction keeps the state off the disk until its commit: a change now (and any write to
		// the hub it makes) could be lost against the state.
		return ErrBusy
	}
	records, err := c.St.PendingProposalWALs()
	if err != nil {
		return err
	}
	if len(records) == 0 {
		return nil
	}
	releaseLedgers, lerr := c.holdLedgers(store.LedgerDomainProposals, store.LedgerDomainApplied, store.LedgerDomainGraph)
	if lerr != nil {
		return lerr
	}
	defer releaseLedgers()
	// A checkpoint may have succeeded before cleanup. Exclude those records
	// before comparing the remaining writes, regardless of replay order.
	pending := records[:0]
	for _, w := range records {
		if slices.ContainsFunc(c.St.S.Applied, func(a *store.Applied) bool {
			return a.ID == w.Applied.ID && a.Proposal == w.Proposal
		}) {
			if err := c.St.CompleteProposalWAL(w.Proposal); err != nil {
				c.logf("proposal %s complete WAL: %v", w.Proposal, err)
			}
			continue
		}
		pending = append(pending, w)
	}
	sort.SliceStable(pending, func(i, j int) bool {
		if pending[i].NextApplied != pending[j].NextApplied {
			return pending[i].NextApplied < pending[j].NextApplied
		}
		return pending[i].Proposal < pending[j].Proposal
	})
	for _, w := range pending {
		if err := c.recoverProposal(ctx, w, pending); err != nil {
			c.logf("proposal %s recovery failed; write-ahead record kept for retry: %v", w.Proposal, err)
		}
	}
	return nil
}

func (c *Curator) recoverProposal(ctx context.Context, w *store.ProposalWAL, pending []*store.ProposalWAL) error {
	c.St.MutateProposals()
	p := c.St.S.Proposal(w.Proposal)
	if p == nil {
		// A weekly pass can make its first automatic write before the new proposal itself reached state.json.
		p = w.ProposalState
		c.St.S.Proposals = append(c.St.S.Proposals, p)
	}
	if w.NextProp > c.St.S.NextProp {
		c.St.S.NextProp = w.NextProp
	}
	// A rejection or edit saved beside an older WAL must survive restart.
	if p.Status != "pending" && p.Status != "later" {
		return fmt.Errorf("提议 %s 的状态已改变，未重放写入", p.ID)
	}
	// Legacy records can contain conflicting full-field replacements. Keep
	// both for reconciliation instead of letting the last replay win.
	if err := c.checkProposalWrites(p, "accept", pending); err != nil {
		return err
	}
	_, err := c.apply(ctx, p, "accept", w.Status == "auto", w.Applied.Run, true)
	var conflict *kbsrc.Conflict
	if err != nil && !errors.As(err, &conflict) {
		return fmt.Errorf("恢复提议 %s：%w", w.Proposal, err)
	}
	return c.checkpointProposal(p)
}

// autoApplySaveBatch controls how many WAL-protected proposals are batched per streaming state.json Save()
// during autoApply.
const autoApplySaveBatch = 10

// autoApply applies pending proposals of the kinds enabled in AutoApplyKinds, never high-risk ones, never in shadow
// mode, and never while a kind's negative-feedback circuit breaker is tripped. Tier 1 safe writeback kinds
// (person_card) bypass the v[1] < 10 cold-start deadlock and instead enforce profile schema checks,
// hub release gating, WAL + readback + Undo, and the 2-undo circuit breaker.
func (c *Curator) autoApply(ctx context.Context, run string, checkpoint bool) (applied int) {
	return c.autoApplyWithLock(ctx, run, checkpoint, false)
}

func (c *Curator) autoApplyWithLock(ctx context.Context, run string, checkpoint, lockStore bool) (applied int) {
	if lockStore {
		c.St.Lock()
	}
	c.ReleaseProfiles()
	cfg := c.Config()
	if cfg.Shadow(c.St.S.Installed, c.now()) || len(cfg.AutoApplyKinds) == 0 {
		if lockStore {
			c.St.Unlock()
		}
		return 0
	}
	prec := c.Precision()
	// Snapshot candidate proposal IDs so releasing c.St.Lock() between proposals is slice-safe.
	ids := make([]string, 0, len(c.St.S.Proposals))
	for _, p := range c.St.S.Proposals {
		if p.Status == "pending" && !p.Shadow && p.Risk != "high" && slices.Contains(cfg.AutoApplyKinds, p.Kind) {
			ids = append(ids, p.ID)
		}
	}
	if lockStore {
		c.St.Unlock()
	}

	var pendingWALs []string
	flushWALsLocked := func() {
		if !checkpoint || len(pendingWALs) == 0 {
			return
		}
		if err := c.St.Save(); err != nil {
			// Leave WALs intact on disk so Recover() replays cleanly on restart.
			c.logf("autoApply batch save (%d proposals): %v", len(pendingWALs), err)
			return
		}
		for _, pid := range pendingWALs {
			if err := c.St.CompleteProposalWAL(pid); err != nil {
				c.logf("proposal %s complete WAL: %v", pid, err)
			}
		}
		pendingWALs = pendingWALs[:0]
	}

	for _, pid := range ids {
		if ctx.Err() != nil {
			break
		}
		if lockStore {
			c.St.Lock()
		}
		cfg := c.Config()
		p := c.St.S.Proposal(pid)
		if p == nil || p.Status != "pending" || p.Shadow || p.Risk == "high" || !slices.Contains(cfg.AutoApplyKinds, p.Kind) {
			if lockStore {
				c.St.Unlock()
			}
			continue
		}
		if c.AutoApplyTripped(p.Kind) {
			if lockStore {
				c.St.Unlock()
			}
			continue
		}
		if isTier1AutoApplyKind(p.Kind) {
			var ch Change
			if json.Unmarshal(p.Change, &ch) != nil || ch.Profile == nil {
				if lockStore {
					c.St.Unlock()
				}
				continue
			}
			if err := kbsrc.CheckProfile(outgoingProfile(ch.Profile)); err != nil {
				if lockStore {
					c.St.Unlock()
				}
				continue
			}
		} else {
			v := prec[p.Kind]
			if v[1] < 10 || float64(v[0])/float64(v[1]) < cfg.AutoApplyMinPrecision {
				if lockStore {
					c.St.Unlock()
				}
				continue
			}
		}
		if c.isProposalFlagged(p) {
			if lockStore {
				c.St.Unlock()
			}
			continue
		}
		c.St.MutateProposals()
		p = c.St.S.Proposal(pid)
		if p == nil {
			if lockStore {
				c.St.Unlock()
			}
			continue
		}
		var err error
		if checkpoint {
			err = c.checkDecisionWAL(p, "accept")
		}
		if err == nil {
			_, err = c.apply(ctx, p, "accept", true, run, checkpoint)
		}
		if err == nil && p.Status == "auto" {
			applied++
		}
		var conflict *kbsrc.Conflict
		if checkpoint && (err == nil || errors.As(err, &conflict)) {
			pendingWALs = append(pendingWALs, p.ID)
			if len(pendingWALs) >= autoApplySaveBatch {
				flushWALsLocked()
			}
		}
		if lockStore {
			c.St.Unlock()
		}
	}
	if len(pendingWALs) > 0 {
		if lockStore {
			c.St.Lock()
		}
		flushWALsLocked()
		if lockStore {
			c.St.Unlock()
		}
	}
	return applied
}

func flagged(s *store.State, p *store.Proposal) bool {
	for _, id := range p.Items {
		if it := s.Items[id]; it != nil && len(it.Flags) > 0 {
			return true
		}
	}
	return false
}

func (c *Curator) isProposalFlagged(p *store.Proposal) bool {
	if flagged(c.St.S, p) {
		return true
	}
	if len(p.Items) == 0 || !c.St.HasItemsSidecar() {
		return false
	}
	for _, id := range p.Items {
		if c.St.S.Items[id] != nil {
			continue
		}
		if it, ok, _ := c.St.LookupItem(id); ok && it != nil && len(it.Flags) > 0 {
			return true
		}
	}
	return false
}

// Unacked are what the curator applied by itself and the user has not looked at.
func (c *Curator) Unacked() []*store.Proposal {
	var out []*store.Proposal
	for _, p := range c.St.S.Proposals {
		if p.Status == "auto" && !p.Acked {
			out = append(out, p)
		}
	}
	return out
}

// Forget removes everything derived from a source the user had the knowledge base forget (kb.forgotten): its
// chats' and people's evidence, items left without evidence, digests, ledger entries and raw answers, the rejections
// of those calls, the report lines quoting what was removed, graph relations resting only on it, and pending
// proposals about it. Automatic migration backups are scrubbed with the same predicate. Ids of a source start with
// "<source>-".
func (c *Curator) Forget(source string) (removed int, err error) {
	return c.ForgetSources([]string{source})
}

// ForgetSources coalesces one or more forgotten source prefixes into a single pass over state, events.jsonl,
// archived event segments, cold archives, and migration backups, serialized with background curation via runMu.
func (c *Curator) ForgetSources(sources []string) (removed int, err error) {
	var clean []string
	for _, src := range sources {
		src = strings.TrimSpace(src)
		if src != "" && !slices.Contains(clean, src) {
			clean = append(clean, src)
		}
	}
	if len(clean) == 0 {
		return 0, nil
	}
	c.lockRun()
	defer c.runMu.Unlock()
	prefixes := make([]string, len(clean))
	needles := make([][]byte, len(clean))
	for i, src := range clean {
		prefixes[i] = src + "-"
		needles[i] = []byte(src + "-")
	}
	from := func(ref string) bool {
		_, id, _ := strings.Cut(ref, "/")
		for _, pfx := range prefixes {
			if strings.HasPrefix(id, pfx) {
				return true
			}
		}
		return false
	}
	sidecarDir := strings.TrimSpace(c.St.Dir)
	defer func() {
		// Unconditionally purge forgotten sources from the isolated stance-v2
		// and analogy sidecars AFTER c.St.Unlock() and STILL inside c.runMu,
		// regardless of whether the primary forget path returned early. Keep
		// primary removed count untouched and log sidecar removals separately.
		if sv2Removed, sv2Err := forgetStanceV2Sidecar(sidecarDir, prefixes); sv2Err != nil {
			err = errors.Join(err, sv2Err)
		} else if sv2Removed > 0 {
			c.logf("enkeep-memory: forget sources purged %d stance-v2 sidecar record(s)", sv2Removed)
		}
		if anRemoved, anErr := forgetAnalogySidecar(sidecarDir, prefixes); anErr != nil {
			err = errors.Join(err, anErr)
		} else if anRemoved > 0 {
			c.logf("enkeep-memory: forget sources purged %d analogy sidecar record(s)", anRemoved)
		}
	}()
	c.St.Lock()
	defer c.St.Unlock()
	releaseDone := func() {}
	if doneHit, herr := c.St.HasDoneIndexMatch(needles); herr != nil || doneHit {
		rel, derr := c.St.AcquireDone()
		if derr != nil {
			return 0, derr
		}
		releaseDone = rel
	}
	defer releaseDone()
	// What the source left in the cold tier goes too: the tier comes in, and its release writes a generation without it
	// and removes the old segment files.
	releaseCold, cerr := c.holdCold()
	if cerr != nil {
		return 0, cerr
	}
	defer releaseCold()
	releaseLedgers, lerr := c.holdAllLedgers()
	if lerr != nil {
		return 0, lerr
	}
	defer releaseLedgers()
	if herr := c.St.HydrateAllEntriesLocked(); herr != nil {
		return 0, herr
	}
	c.St.BeginEventBatch()
	defer func() { _ = c.St.EndEventBatch() }()
	nextForgetEpoch := c.recordForgetSourcesInMemory(clean, c.St.S.ForgetEpoch)
	drainSeq, _, _ := c.drainLiveDeltaKeepEpochsLocked()
	removed, stateChanged, ferr := c.forgetWithStatus(from)
	if ferr != nil {
		return removed, ferr
	}
	var saveErr error
	if endSeq, _, derr := c.drainLiveDeltaKeepEpochsLocked(); derr == nil && endSeq > drainSeq {
		drainSeq = endSeq
	}
	if removed > 0 || stateChanged || !c.trySkipZeroHitForgetLocked(clean, drainSeq) {
		c.St.S.ForgetEpoch = nextForgetEpoch
		if c.St.S.ForgottenSources == nil {
			c.St.S.ForgottenSources = map[string]uint64{}
		}
		for _, src := range clean {
			c.St.S.ForgottenSources[src] = nextForgetEpoch
		}
		stage1 := func() error {
			if c.St.HasColdTier() {
				// The cold generation without the source is committed before state.json shrinks: no crash can bring
				// back from the old segments what was forgotten.
				return c.St.RetierHeld()
			}
			return c.St.Save()
		}
		_, saveErr = c.commitTwoPhaseLocked(stage1, drainSeq)
	}
	backupErr := c.St.EditBackupsIfContainsAny(needles, func(raw []byte) ([]byte, error) {
		return c.forgetBackup(raw, from)
	})
	ckptErr := forgetInDailyCheckpoints(c.St.Dir, needles, from, c.logf)
	err = errors.Join(saveErr, backupErr, ckptErr)
	releaseDone()
	releaseLedgers()
	if removed > 0 || stateChanged {
		memguard.Reclaim("forget")
	}
	return removed, err
}

// forgetBackup uses the typed before/after states only to discover what Forget changed. The original JSON supplies
// every retained value, so unknown fields and absent optional fields stay as the rollback snapshot had them.
func (c *Curator) forgetBackup(raw []byte, from func(ref string) bool) ([]byte, error) {
	raw = forgetLegacyMemory(raw, from)
	before := &store.State{}
	if err := json.Unmarshal(raw, before); err != nil {
		return nil, fmt.Errorf("decode state: %w", err)
	}
	after := &store.State{}
	if err := json.Unmarshal(raw, after); err != nil {
		return nil, fmt.Errorf("decode state: %w", err)
	}
	base, err := json.Marshal(before)
	if err != nil {
		return nil, err
	}
	// Dir: "" and NoEvents: true prevent backup diffing from re-scanning real events.jsonl, raw/, or archive/.
	bc := c.CloneForIsolatedRun(&store.Store{Dir: "", S: after, Now: c.St.Now, NoEvents: true}, nil)
	bc.forget(from)
	changed, err := json.Marshal(after)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(base, changed) {
		return raw, nil
	}
	return mergeBackupJSON(raw, base, changed)
}

// mergeBackupJSON applies known-field changes from before to after without discarding JSON fields unknown to this
// build. Original raw values are embedded directly whenever their known representation did not change.
func mergeBackupJSON(original, before, after json.RawMessage) (json.RawMessage, error) {
	if bytes.Equal(before, after) {
		return original, nil
	}
	if len(original) == 0 {
		return after, nil
	}
	originalObject, originalOK := backupObject(original)
	beforeObject, beforeOK := backupObject(before)
	afterObject, afterOK := backupObject(after)
	if originalOK && beforeOK && afterOK {
		out := make(map[string]json.RawMessage, len(originalObject))
		for k, v := range originalObject {
			out[k] = v
		}
		for k, b := range beforeObject {
			a, keep := afterObject[k]
			if !keep {
				delete(out, k)
				continue
			}
			o, exists := originalObject[k]
			if !exists && bytes.Equal(b, a) {
				continue // an absent optional field or zero value, not a change to the snapshot
			}
			merged, err := mergeBackupJSON(o, b, a)
			if err != nil {
				return nil, err
			}
			out[k] = merged
		}
		for k, a := range afterObject {
			if _, existed := beforeObject[k]; existed {
				continue
			}
			o, exists := originalObject[k]
			if !exists {
				out[k] = a
				continue
			}
			merged, err := mergeBackupJSON(o, nil, a)
			if err != nil {
				return nil, err
			}
			out[k] = merged
		}
		return marshalBackupObject(out), nil
	}

	originalArray, originalOK := backupArray(original)
	beforeArray, beforeOK := backupArray(before)
	afterArray, afterOK := backupArray(after)
	if originalOK && beforeOK && afterOK {
		return mergeBackupArray(originalArray, beforeArray, afterArray)
	}
	return after, nil
}

func backupObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, false
	}
	return out, true
}

func backupArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, false
	}
	var out []json.RawMessage
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, false
	}
	return out, true
}

func mergeBackupArray(original, before, after []json.RawMessage) (json.RawMessage, error) {
	if len(original) != len(before) {
		return nil, fmt.Errorf("original and typed backup arrays differ in length")
	}
	// Most Forget edits only remove elements. Matching the unchanged typed values keeps each original element,
	// including any unknown fields in it, exactly as it was.
	merged := make([]json.RawMessage, 0, len(after))
	cursor := 0
	subsequence := true
	for _, a := range after {
		found := -1
		for i := cursor; i < len(before); i++ {
			if bytes.Equal(before[i], a) {
				found = i
				break
			}
		}
		if found < 0 {
			subsequence = false
			break
		}
		merged = append(merged, original[found])
		cursor = found + 1
	}
	if subsequence {
		return marshalBackupArray(merged), nil
	}

	// Memory events are the one array Forget can both remove from and append to while settling contradictions.
	// AddEvent identifies an event by day, kind, anchor and the other entry; use the same identity to merge it.
	if index, ids, ok := backupEventIDs(before, after); ok {
		merged = merged[:0]
		for i, a := range after {
			if j, exists := index[ids[i]]; exists {
				m, err := mergeBackupJSON(original[j], before[j], a)
				if err != nil {
					return nil, err
				}
				merged = append(merged, m)
			} else {
				merged = append(merged, a)
			}
		}
		return marshalBackupArray(merged), nil
	}

	// Proposals and runs are edited in place, never removed or reordered by Forget.
	if len(before) == len(after) {
		merged = merged[:0]
		for i, a := range after {
			m, err := mergeBackupJSON(original[i], before[i], a)
			if err != nil {
				return nil, err
			}
			merged = append(merged, m)
		}
		return marshalBackupArray(merged), nil
	}
	// A known array of scalars (for example memory status weeks) has no unknown object fields to preserve.
	scalars := true
	for _, value := range after {
		trimmed := bytes.TrimSpace(value)
		if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
			scalars = false
			break
		}
	}
	if scalars {
		return marshalBackupArray(after), nil
	}
	return nil, fmt.Errorf("cannot preserve unknown fields in changed backup array")
}

func backupEventIDs(before, after []json.RawMessage) (map[string]int, []string, bool) {
	index := make(map[string]int, len(before))
	for i, raw := range before {
		id, ok := backupEventID(raw)
		if !ok {
			return nil, nil, false
		}
		if _, duplicate := index[id]; duplicate {
			return nil, nil, false
		}
		index[id] = i
	}
	ids := make([]string, len(after))
	seen := make(map[string]bool, len(after))
	for i, raw := range after {
		id, ok := backupEventID(raw)
		if !ok || seen[id] {
			return nil, nil, false
		}
		ids[i], seen[id] = id, true
	}
	return index, ids, true
}

func backupEventID(raw json.RawMessage) (string, bool) {
	object, ok := backupObject(raw)
	if !ok {
		return "", false
	}
	day, hasDay := object["day"]
	kind, hasKind := object["kind"]
	if !hasDay || !hasKind {
		return "", false
	}
	return string(day) + "\x00" + string(kind) + "\x00" + string(object["anchor"]) + "\x00" + string(object["with"]), true
}

func marshalBackupObject(object map[string]json.RawMessage) json.RawMessage {
	keys := make([]string, 0, len(object))
	for k := range object {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := []byte{'{'}
	for i, k := range keys {
		if i > 0 {
			out = append(out, ',')
		}
		key, _ := json.Marshal(k)
		out = append(out, key...)
		out = append(out, ':')
		out = append(out, object[k]...)
	}
	return append(out, '}')
}

func marshalBackupArray(array []json.RawMessage) json.RawMessage {
	out := []byte{'['}
	for i, value := range array {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, value...)
	}
	return append(out, ']')
}

// reconcileWorkers bounds concurrent kb.get RPCs during S08_reconcile.
const reconcileWorkers = 4

// isReconcilableKBRef reports whether ref names a real knowledge-base entity backed by kb.get.
// Empty refs and non-KB source prefixes (memory/, ledger/, agents/, asks/, todos/, about/, chats/persona-*)
// return ok=false so reconcile never issues redundant or bogus kb.get RPCs against them.
func isReconcilableKBRef(ref string) (kind, id string, ok bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", "", false
	}
	kind, id, hasSlash := strings.Cut(ref, "/")
	if !hasSlash || kind == "" || id == "" {
		return "", "", false
	}
	switch kind {
	case "chats":
		if strings.HasPrefix(id, convsrc.Prefix) {
			return "", "", false
		}
		return kind, id, true
	case "docs", "meetings", "events", "recordings", "people", "projects":
		return kind, id, true
	default:
		return "", "", false
	}
}

// reconcile forgets every KB entity the curator derived data from that the knowledge base no longer has
// (locked-store convenience wrapper).
func (c *Curator) reconcile(ctx context.Context) int {
	removed, _, _ := c.reconcileExec(ctx, false)
	return removed
}

// reconcileExec deduplicates Done refs via checked, filters non-KB prefixes, checks existence with 4-way
// controlled concurrency WITHOUT holding c.St.Lock() (when lockStore is true), strictly distinguishes
// kbsrc.ErrNotFound from transient errors (never deleting memory on transient errors), and invokes c.forget
// once over the collected gone set using streaming RewriteEvents.
func (c *Curator) reconcileExec(ctx context.Context, lockStore bool) (removed, transientErrs int, err error) {
	if c.Src == nil {
		return 0, 0, nil
	}
	type kbTarget struct {
		ref  string
		kind string
		id   string
	}
	if lockStore {
		c.St.Lock()
	}
	releaseDone, derr := c.St.AcquireDone()
	if derr != nil {
		if lockStore {
			c.St.Unlock()
		}
		return 0, 0, derr
	}
	checked := map[string]bool{}
	var targets []kbTarget
	rangeErr := c.St.RangeDone(func(d *store.Done) error {
		if d == nil || d.Chat == "" || checked[d.Chat] {
			return nil
		}
		checked[d.Chat] = true
		if kind, id, ok := isReconcilableKBRef(d.Chat); ok {
			targets = append(targets, kbTarget{ref: d.Chat, kind: kind, id: id})
		}
		return nil
	})
	releaseDone()
	if lockStore {
		c.St.Unlock()
	}
	if rangeErr != nil {
		return 0, 0, rangeErr
	}
	if len(targets) == 0 {
		return 0, 0, nil
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].ref < targets[j].ref })

	var mu sync.Mutex
	gone := map[string]bool{}
	loggedErrs := 0
	parallel(ctx, reconcileWorkers, len(targets), func(i int) {
		if ctx.Err() != nil {
			return
		}
		t := targets[i]
		_, gerr := c.Src.Get(ctx, t.kind, t.id)
		if gerr == nil {
			return
		}
		if errors.Is(gerr, kbsrc.ErrNotFound) {
			mu.Lock()
			gone[t.ref] = true
			mu.Unlock()
			return
		}
		// Transient timeout / network / RPC error: NEVER treat as deleted.
		if ctx.Err() != nil {
			return
		}
		mu.Lock()
		transientErrs++
		if loggedErrs < 20 {
			loggedErrs++
			c.logf("reconcile: transient error checking %s (kept safely): %v", t.ref, gerr)
		}
		mu.Unlock()
	})
	if ctx.Err() != nil {
		return 0, transientErrs, ctx.Err()
	}
	if transientErrs > 20 {
		c.logf("reconcile: %d total transient kb.get errors (all kept safely)", transientErrs)
	}
	if len(gone) == 0 {
		return 0, transientErrs, nil
	}

	if lockStore {
		c.St.Lock()
		defer c.St.Unlock()
	}
	releaseDone, derr = c.St.AcquireDone()
	if derr != nil {
		return 0, transientErrs, derr
	}
	defer releaseDone()
	releaseCold, cerr := c.holdCold()
	if cerr != nil {
		return 0, transientErrs, cerr
	}
	defer releaseCold()
	releaseLedgers, lerr := c.holdAllLedgers()
	if lerr != nil {
		return 0, transientErrs, lerr
	}
	defer releaseLedgers()
	c.St.BeginEventBatch()
	defer func() { _ = c.St.EndEventBatch() }()
	removed, ferr := c.forget(func(ref string) bool { return gone[ref] })
	if ferr != nil {
		return removed, transientErrs, ferr
	}
	return removed, transientErrs, nil
}

func (c *Curator) forget(from func(ref string) bool) (removed int, err error) {
	removed, _, err = c.forgetWithStatus(from)
	return removed, err
}

func (c *Curator) forgetWithStatus(from func(ref string) bool) (removed int, stateChanged bool, err error) {
	keepEv := func(ev []store.Evidence) []store.Evidence {
		return slices.DeleteFunc(ev, func(e store.Evidence) bool { return from(e.Chat) })
	}
	hasEvMatch := func(ev []store.Evidence) bool {
		for _, e := range ev {
			if from(e.Chat) {
				return true
			}
		}
		return false
	}
	// gone is the text derived from the forgotten sources that this removes; reports that quote it lose the lines.
	var gone []string
	itemsHit := false
	for _, it := range c.St.S.Items {
		if it != nil && hasEvMatch(it.Evidence) {
			itemsHit = true
			break
		}
	}
	if itemsHit {
		items := c.St.MutateItems()
		for id, it := range items {
			n := len(it.Evidence)
			it.Evidence = keepEv(it.Evidence)
			removed += n - len(it.Evidence)
			if len(it.Evidence) == 0 {
				gone = append(gone, it.Claim)
				delete(items, id)
				stateChanged = true
			} else if len(it.Evidence) != n {
				it.Sources = sources(it.Evidence)
				stateChanged = true
			}
		}
	}
	// A judgement is the owner's own words about how they chose: it goes with its source, and the patterns and traits
	// built on it are counted again without it. A rule loses the lines it rests on, and goes when none is left.
	for id, j := range c.St.S.Judgements {
		if from(j.Chat) {
			gone = append(gone, j.Claim, j.Choice, j.Why)
			delete(c.St.S.Judgements, id)
			removed++
			stateChanged = true
		}
	}
	for id, r := range c.St.S.Rules {
		n := len(r.Evidence)
		r.Evidence = keepEv(r.Evidence)
		if len(r.Evidence) != n {
			removed += n - len(r.Evidence)
			stateChanged = true
		}
		if len(r.Evidence) == 0 && !r.Edited {
			gone = append(gone, r.Text)
			delete(c.St.S.Rules, id)
			stateChanged = true
		}
	}
	legacyBefore := bytes.Clone(c.St.S.LegacyMemory)
	n, texts, droppedQuoteRefs, droppedEntryIDs := c.forgetEntriesWithDropped(from)
	removed += n
	if n > 0 || !bytes.Equal(legacyBefore, c.St.S.LegacyMemory) {
		stateChanged = true
	}
	if serr := scrubPeriodicSidecarsForForget(c.stateDir(), from, droppedEntryIDs); serr != nil {
		c.logf("curate: scrub periodic sidecars on forget: %v", serr)
	}
	gone = append(gone, texts...)
	for k, d := range c.St.S.Digests {
		if from(d.Chat) {
			for _, pt := range d.Points {
				gone = append(gone, pt.Text)
			}
			delete(c.St.S.Digests, k)
			removed++
			stateChanged = true
		}
	}
	// A rejection is keyed by the call it came from, so it goes with that call's ledger entry; its claim is the
	// model's reading of the source; the Done lookup goes through the byte-offset index.
	rejBefore := len(c.St.S.Rejections)
	c.St.S.Rejections = slices.DeleteFunc(c.St.S.Rejections, func(r store.Rejection) bool {
		d, ok, derr := c.St.DoneGet(r.Key)
		if derr != nil || !ok || d == nil || !from(d.Chat) {
			return false
		}
		gone = append(gone, r.Claim)
		removed++
		return true
	})
	if len(c.St.S.Rejections) != rejBefore {
		stateChanged = true
	}
	// Hot Done records are removed from done-index.jsonl by an atomic line rewrite
	// (ScrubDoneByChat); archive monthly gz segments are scrubbed later by
	// ScrubColdArchivesWithQuotes, which also adds their keys to droppedDoneKeys and
	// removes their raw files.
	droppedDoneKeys := map[string]bool{}
	droppedDone, _, serr := c.St.ScrubDoneByChat(from)
	if serr != nil {
		return removed, stateChanged, serr
	}
	for _, d := range droppedDone {
		if d != nil && d.Key != "" {
			droppedDoneKeys[d.Key] = true
		}
		if c.St.Dir != "" && d != nil && d.Raw != "" {
			_ = os.Remove(filepath.Join(c.St.Dir, "raw", filepath.Base(d.Raw)))
		}
	}
	if len(droppedDone) > 0 {
		stateChanged = true
	}
	for k := range c.St.S.Triage {
		if from(k) {
			delete(c.St.S.Triage, k)
			stateChanged = true
		}
	}
	// The units a day admitted are kept across reruns (recordAdmitted): a forgotten source's leave with it.
	for day, refs := range c.St.S.Admitted {
		if kept := slices.DeleteFunc(slices.Clone(refs), from); len(kept) != len(refs) {
			if len(kept) == 0 {
				delete(c.St.S.Admitted, day)
			} else {
				c.St.S.Admitted[day] = kept
			}
			stateChanged = true
		}
	}
	// Scrub forgotten units from in-progress reread markers, partial-refusal backups,
	// and authoritative-read epoch tokens so forgotten sources never linger in state.json
	// or get restored on a resumed partial refusal.
	if len(c.St.S.ClaimsReread) > 0 {
		for rk, toks := range c.St.S.ClaimsReread {
			kept := slices.DeleteFunc(slices.Clone(toks), func(tok string) bool {
				u, _, ok := splitClaimRereadToken(tok)
				return ok && from(u)
			})
			if len(kept) != len(toks) {
				stateChanged = true
				if len(kept) == 0 {
					delete(c.St.S.ClaimsReread, rk)
				} else {
					c.St.S.ClaimsReread[rk] = kept
				}
			}
		}
		if len(c.St.S.ClaimsReread) == 0 {
			c.St.S.ClaimsReread = nil
		}
	}
	if len(c.St.S.ClaimsRereadBackups) > 0 {
		for rk, byTok := range c.St.S.ClaimsRereadBackups {
			for tok, byID := range byTok {
				if u, _, ok := splitClaimRereadToken(tok); ok && from(u) {
					delete(byTok, tok)
					stateChanged = true
					continue
				}
				for id, cl := range byID {
					if cl == nil {
						delete(byID, id)
						stateChanged = true
						continue
					}
					if forgetClaimsUnits(cl, from) {
						stateChanged = true
						if len(cl.G) == 0 && !cl.Rejected() {
							delete(byID, id)
						}
					}
				}
				if len(byID) == 0 {
					delete(byTok, tok)
					stateChanged = true
				}
			}
			if len(byTok) == 0 {
				delete(c.St.S.ClaimsRereadBackups, rk)
			}
		}
		if len(c.St.S.ClaimsRereadBackups) == 0 {
			c.St.S.ClaimsRereadBackups = nil
		}
	}
	if len(c.St.S.AuthoritativeReadEpochs) > 0 {
		for tok := range c.St.S.AuthoritativeReadEpochs {
			if u, _, ok := splitClaimRereadToken(tok); ok && from(u) {
				delete(c.St.S.AuthoritativeReadEpochs, tok)
				stateChanged = true
			}
		}
		if len(c.St.S.AuthoritativeReadEpochs) == 0 {
			c.St.S.AuthoritativeReadEpochs = nil
		}
	}
	c.forgetMu.Lock()
	if len(c.authReadEpoch) > 0 {
		for tok := range c.authReadEpoch {
			if u, _, ok := splitClaimRereadToken(tok); ok && from(u) {
				delete(c.authReadEpoch, tok)
			}
		}
		if len(c.authReadEpoch) == 0 {
			c.authReadEpoch = nil
		}
	}
	c.forgetMu.Unlock()
	if g := c.St.S.Graph; g != nil {
		graphHit := false
		for _, a := range g.Assertions {
			if a != nil && hasEvMatch(a.Evidence) {
				graphHit = true
				break
			}
		}
		if !graphHit {
			for _, nd := range g.Nodes {
				if nd == nil {
					continue
				}
				if slices.ContainsFunc(nd.Refs, from) ||
					slices.ContainsFunc(nd.Aliases, func(a store.Alias) bool { return a.Evidence != nil && from(a.Evidence.Chat) }) {
					graphHit = true
					break
				}
			}
		}
		if graphHit {
			mg := c.St.MutateGraph()
			for id, a := range mg.Assertions {
				n := len(a.Evidence)
				a.Evidence = keepEv(a.Evidence)
				if len(a.Evidence) != n {
					stateChanged = true
				}
				if n > 0 && len(a.Evidence) == 0 && a.Source == "extract" {
					delete(mg.Assertions, id)
					removed++
					stateChanged = true
				}
			}
			for _, nd := range mg.Nodes {
				beforeRefs, beforeAl := len(nd.Refs), len(nd.Aliases)
				nd.Refs = slices.DeleteFunc(nd.Refs, from)
				nd.Aliases = slices.DeleteFunc(nd.Aliases, func(a store.Alias) bool { return a.Evidence != nil && from(a.Evidence.Chat) })
				if len(nd.Refs) != beforeRefs || len(nd.Aliases) != beforeAl {
					stateChanged = true
				}
			}
			mg.BumpRev()
		}
	}
	// The attribution checks quote the source's lines; the intersection list counted its dealings. A contact the
	// user added or removed by hand stays with its choice, without the counts.
	chkBefore := len(c.St.S.SpeakerChecks)
	c.St.S.SpeakerChecks = slices.DeleteFunc(c.St.S.SpeakerChecks, func(chk entry.SpeakerCheck) bool {
		if from(chk.Ref) {
			removed++
			return true
		}
		return false
	})
	if len(c.St.S.SpeakerChecks) != chkBefore {
		stateChanged = true
	}
	contactsHit := false
	for who := range c.St.S.Contacts {
		if from("people/" + speaker.PersonID(who)) {
			contactsHit = true
			break
		}
	}
	if contactsHit {
		contacts := c.St.MutateContacts()
		for who, ct := range contacts {
			if !from("people/" + speaker.PersonID(who)) {
				continue
			}
			if ct.Manual == "" {
				delete(contacts, who)
			} else {
				ct.Ties, ct.Score = map[string]int{}, 0
			}
			removed++
			stateChanged = true
		}
	}
	propsHit := false
	for _, p := range c.St.S.Proposals {
		if p == nil {
			continue
		}
		if ((p.Status == "pending" || p.Status == "later" || p.Status == "blocked") && from(p.Target)) || hasEvMatch(p.Evidence) {
			propsHit = true
			break
		}
	}
	if propsHit {
		for _, p := range c.St.MutateProposals() {
			if (p.Status == "pending" || p.Status == "later" || p.Status == "blocked") && from(p.Target) {
				p.Status, p.Decided = "expired", c.today()
				stateChanged = true
			}
			before := len(p.Evidence)
			p.Evidence = keepEv(p.Evidence)
			if len(p.Evidence) != before {
				stateChanged = true
			}
		}
	}
	for _, r := range c.St.S.Runs {
		before := len(r.Refusals)
		r.Refusals = slices.DeleteFunc(r.Refusals, func(x store.Refusal) bool {
			if from(x.Unit) {
				gone = append(gone, x.Unit) // its report line names the unit by its ref
				return true
			}
			return false
		})
		if len(r.Refusals) != before {
			stateChanged = true
		}
	}
	if c.St.Dir != "" && !c.St.NoEvents {
		scrubLegacy := func(raw []byte) []byte {
			wrapped := forgetLegacyMemory(marshalBackupObject(map[string]json.RawMessage{"memory": raw}), from)
			if top, ok := backupObject(wrapped); ok && len(top["memory"]) > 0 {
				return top["memory"]
			}
			return raw
		}
		if coldRemoved, extraGone, cerr := c.St.ScrubColdArchivesWithQuotes(from, droppedDoneKeys, gone, scrubLegacy, droppedQuoteRefs); cerr != nil {
			c.logf("cold archive scrub: %v", cerr)
		} else {
			removed += coldRemoved
			gone = append(gone, extraGone...)
		}
		if len(droppedDoneKeys) > 0 && len(c.St.S.Rejections) > 0 {
			before := len(c.St.S.Rejections)
			c.St.S.Rejections = slices.DeleteFunc(c.St.S.Rejections, func(r store.Rejection) bool {
				if droppedDoneKeys[r.Key] {
					gone = append(gone, r.Claim)
					removed++
					return true
				}
				return false
			})
			if len(c.St.S.Rejections) != before {
				stateChanged = true
			}
		}
	}
	for _, r := range c.St.S.Runs {
		updated := scrubReport(r.Report, gone)
		if updated != r.Report {
			r.Report = updated
			stateChanged = true
		}
	}
	return removed, stateChanged, nil
}

// forgottenNote ends a report that lost lines to a forgotten source.
const forgottenNote = "（有内容来自已经遗忘的来源，已从这份报告里删掉。）"

// scrubReport drops every line of a stored report that quotes any of the texts. A report is written from the
// counts and the state of its day, so it cannot be written again later; the lines that quoted the forgotten
// source go, and a note at the end says so.
func scrubReport(report string, texts []string) string {
	var needles []string
	for _, t := range texts {
		if t = strings.TrimSpace(t); len([]rune(t)) >= 2 {
			needles = append(needles, t)
		}
	}
	if report == "" || len(needles) == 0 {
		return report
	}
	lines := strings.Split(report, "\n")
	out := lines[:0]
	for _, l := range lines {
		if !slices.ContainsFunc(needles, func(n string) bool { return strings.Contains(l, n) }) {
			out = append(out, l)
		}
	}
	if len(out) == len(lines) {
		return report
	}
	text := strings.Join(out, "\n")
	if !strings.Contains(text, forgottenNote) {
		text = strings.TrimRight(text, "\n") + "\n\n" + forgottenNote + "\n"
	}
	return text
}

// World write-back (5.4, exit C). A ⑤ fact of the week that rests on the original words goes to the person or
// project it is about, even with a single source: then it is marked "单一来源" (entry.SingleSource) on the entry and
// in the written line, and becomes a plain fact once a second independent source says it. A fact without a quote, or
// about nobody the knowledge base has, is not written. K7 off writes nothing about others.

// singleSourceMark ends a written line that rests on one source so far.
const singleSourceMark = "单一来源"

// kbLine is the words of a line written into the knowledge base, in the output language (5.0): the knowledge base
// is read by the assistant and the user in their language, whatever language the plugin's own page uses.
type kbLine struct{ Fact, Single, Sep, Open, Close string }

func kbWords(lang string) kbLine {
	switch {
	case strings.HasPrefix(lang, "zh"):
		return kbLine{Fact: "事实：", Single: singleSourceMark, Sep: "；", Open: "（", Close: "）"}
	case strings.HasPrefix(lang, "ja"):
		return kbLine{Fact: "事実：", Single: "単一ソース", Sep: "、", Open: "（", Close: "）"}
	}
	return kbLine{Fact: "Fact: ", Single: "single source", Sep: "; ", Open: " (", Close: ")"}
}

// worldSources counts an entry's independent sources: distinct units, one unit however often it is cited, and units
// carrying the same words (a cross-post, a forward) as one.
func worldSources(s *store.State, ev []entry.Evidence) int {
	var se []store.Evidence
	for _, e := range ev {
		se = append(se, store.Evidence{Chat: e.Ref, Quote: s.QuoteOf(e)})
	}
	return sources(se)
}

// worldTarget is the knowledge-base entity a ⑤ entry is written to: its subject, else its person, else its object
// ("person:<id>" → people/<id>, "project:<id>" → projects/<id>), when the knowledge base has it.
func worldTarget(e *entry.Entry, k *known) string {
	for _, ref := range []string{e.Subject, e.Person, e.Target, e.Object} {
		kind, id, ok := strings.Cut(ref, ":")
		if !ok {
			continue
		}
		switch {
		case kind == "person" && k.people[id] != "":
			return "people/" + id
		case kind == "project" && k.projects[id] != "":
			return "projects/" + id
		}
	}
	return ""
}

// proposeWorld proposes writing the week's ⑤ facts to their people and projects.
func (c *Curator) proposeWorld(ctx context.Context, days []string, run *store.Run) {
	c.proposeWorldWithKnown(days, nil, func() *known { return c.knownEntities(ctx) }, run)
}

// proposeWorldWithKnown proposes writing the week's ⑤ facts using pre-fetched known entities (zero RPCs when k != nil).
func (c *Curator) proposeWorldWithKnown(days []string, k *known, loadKnown func() *known, run *store.Run) {
	if !entry.On(c.St.S.Switches, entry.K7WorldFacts) || len(days) == 0 {
		return
	}
	n := 0
	for _, e := range EntriesOf(c.St.S, entry.World, nil) {
		if n >= PinsPerWeek {
			break
		}
		if e.Last < days[0] || e.Last > days[len(days)-1] || e.Commitment != nil {
			continue
		}
		entryEvs := c.St.S.EntryEvidence(e)
		var quoted *entry.Evidence
		for i := range entryEvs {
			if strings.TrimSpace(c.St.S.QuoteOf(entryEvs[i])) != "" {
				quoted = &entryEvs[i]
				break
			}
		}
		if quoted == nil {
			continue // no original words: nothing to write
		}
		if k == nil && loadKnown != nil {
			k = loadKnown()
		}
		if k == nil {
			continue
		}
		target := worldTarget(e, k)
		if target == "" {
			continue
		}
		if ss := worldSources(c.St.S, entryEvs) < 2; e.SingleSource != ss {
			e = c.mutateEntryPtr(e)
			e.SingleSource = ss
		}
		text := e.Shown()
		w := kbWords(c.language())
		mark := fmt.Sprintf("%s %s #%d", refName(quoted.Ref), quoted.Day, quoted.N)
		if e.SingleSource {
			mark += w.Sep + w.Single
		}
		kind, id, _ := strings.Cut(target, "/")
		line := "- " + w.Fact + text + w.Open + mark + w.Close
		var ev []store.Evidence
		for _, x := range entryEvs {
			ev = append(ev, store.Evidence{Chat: x.Ref, Day: x.Day, N: x.N, Speaker: x.Speaker, Role: x.Role, Quote: c.St.S.QuoteOf(x)})
		}
		detail := fmt.Sprintf("写进「%s」：%d 个独立来源", target, worldSources(c.St.S, entryEvs))
		if e.SingleSource {
			detail = fmt.Sprintf("写进「%s」：目前只有一个来源，标「%s」，有第二个来源后去掉", target, singleSourceMark)
		}
		p := c.propose("pin_fact", "事实："+text, detail, target,
			Change{Update: &wire.KBUpdateParams{Kind: kind, ID: id}, PinLine: line}, []string{e.ID}, ev, "")
		if p.Created == c.today() {
			n++
			run.Counts["proposal_world"]++
			if e.SingleSource {
				run.Counts["proposal_world_single_source"]++
			}
		}
	}
}

// Commitments (5.4 "值得记的事", 5.7): due within CommitmentWarnDays they go into the weekly report; past due with no
// sign of being done they are flagged PossiblyOverdue, never closed by the curator.
const (
	CommitmentWarnDays = 3
	PossiblyOverdue    = "possibly_overdue" // entry flag; the page says 「可能逾期」
)

// CommitmentsDue lists the live commitments not done: due within CommitmentWarnDays of today (the weekly report's
// "coming up"), and past due (flagged possibly overdue). Both are ordered by due date.
func CommitmentsDue(s *store.State, today string) (due, overdue []*entry.Entry) {
	for _, e := range s.Entries {
		cm := e.Commitment
		if cm == nil || cm.Due == "" || cm.Done != "" || !e.Live() {
			continue
		}
		switch {
		case cm.Due < today:
			overdue = append(overdue, e)
		case cm.Due <= addDays(today, CommitmentWarnDays):
			due = append(due, e)
		}
	}
	byDue := func(xs []*entry.Entry) {
		sort.Slice(xs, func(i, j int) bool {
			if xs[i].Commitment.Due != xs[j].Commitment.Due {
				return xs[i].Commitment.Due < xs[j].Commitment.Due
			}
			return xs[i].ID < xs[j].ID
		})
	}
	byDue(due)
	byDue(overdue)
	return due, overdue
}

// markCommitments flags past-due commitments with no sign of being done as possibly overdue, and takes the flag off
// one that has since been done or moved; the status is left as it is. It returns how many are due soon and overdue.
func (c *Curator) markCommitments(today string, run *store.Run) (due, overdue int) {
	if c.St != nil && c.St.HasColdTier() && !c.St.ColdLoaded() {
		coldCommitIDs := map[string]bool{}
		_ = c.St.S.StreamColdEntryBatches(store.DefaultColdStreamBatchSize, false, func(batch []*entry.Entry) error {
			for _, e := range batch {
				if e == nil {
					continue
				}
				if (e.Commitment != nil && e.Live() && e.Commitment.Done == "" && e.Commitment.Due != "") ||
					slices.Contains(e.Flags, PossiblyOverdue) {
					coldCommitIDs[e.ID] = true
				}
			}
			return nil
		})
		if len(coldCommitIDs) > 0 {
			_, _ = c.St.FaultInBatch(coldCommitIDs)
		}
	}
	d, o := CommitmentsDue(c.St.S, today)
	late := map[string]bool{}
	now := c.now().UTC().Format(time.RFC3339)
	for _, e := range o {
		late[e.ID] = true
		if !slices.Contains(e.Flags, PossiblyOverdue) {
			e = c.mutateEntryPtr(e)
			e.Flags = append(e.Flags, PossiblyOverdue)
			e.Updated = now
			c.event(entry.Event{
				V:      entry.EventVersionV2,
				At:     now,
				Run:    run.ID,
				Kind:   entry.EvStatus,
				Entry:  e.ID,
				From:   string(e.Status),
				To:     string(e.Status),
				Detail: PossiblyOverdue,
				Patch:  entry.MarshalPatch(&entry.EventPatch{FlagsAdd: []string{PossiblyOverdue}}),
			})
		}
	}
	for _, id := range sortedKeys(c.St.S.Entries) {
		e := c.St.S.Entries[id]
		if !late[e.ID] && slices.Contains(e.Flags, PossiblyOverdue) {
			e = c.mutateEntry(id)
			e.Flags = deleteFuncNil(e.Flags, func(f string) bool { return f == PossiblyOverdue })
			e.Updated = now
			c.event(entry.Event{
				V:      entry.EventVersionV2,
				At:     now,
				Run:    run.ID,
				Kind:   entry.EvStatus,
				Entry:  e.ID,
				From:   string(e.Status),
				To:     string(e.Status),
				Detail: "not_overdue",
				Patch:  entry.MarshalPatch(&entry.EventPatch{FlagsDel: []string{PossiblyOverdue}}),
			})
		}
	}
	run.Counts["commitments_due_soon"] = len(d)
	run.Counts["commitments_possibly_overdue"] = len(o)
	return len(d), len(o)
}

// ---- v0.5 Tier 1 auto-apply circuit breaker & Tier 2 high-leverage confirmations --------------------

const (
	autoApplyBreakerPrefix      = "auto_apply.breaker."
	autoApplyConsecutiveUndoMax = 2
	autoApplyWindowUndoMax      = 2
	autoApplyWindowDays         = 30
)

func isTier1AutoApplyKind(kind string) bool {
	return kind == "person_card"
}

func autoApplyBreakerKey(kind string) string {
	return autoApplyBreakerPrefix + strings.TrimSpace(kind)
}

func parseBreakerReset(val string) (appliedStart, propStart int) {
	rest, ok := strings.CutPrefix(val, "reset@")
	if !ok {
		return 0, 0
	}
	parts := strings.Split(rest, "#")
	if len(parts) >= 2 {
		if n, err := strconv.Atoi(parts[1]); err == nil && n > 0 {
			appliedStart = n
		}
	}
	if len(parts) >= 3 {
		if n, err := strconv.Atoi(parts[2]); err == nil && n > 0 {
			propStart = n
		}
	}
	return appliedStart, propStart
}

// evaluateAutoApplyBreaker checks whether kind crossed the negative-feedback circuit-breaker threshold
// (>= 2 consecutive Undos, or >= 2 Undos / wrong verdicts within 30 days) and persists the tripped cursor.
// Call with the store lock held.
func (c *Curator) evaluateAutoApplyBreaker(kind string) bool {
	kind = strings.TrimSpace(kind)
	if kind == "" || c == nil || c.St == nil || c.St.S == nil {
		return false
	}
	key := autoApplyBreakerKey(kind)
	cur := c.St.S.Cursors[key]
	if strings.HasPrefix(cur, "tripped@") {
		return true
	}
	appliedStart, propStart := parseBreakerReset(cur)
	if appliedStart > len(c.St.S.Applied) {
		appliedStart = len(c.St.S.Applied)
	}
	if propStart > len(c.St.S.Proposals) {
		propStart = len(c.St.S.Proposals)
	}

	// 1. Consecutive Undos on this kind (newest first).
	consec := 0
	for i := len(c.St.S.Applied) - 1; i >= appliedStart; i-- {
		a := c.St.S.Applied[i]
		if a == nil || a.Kind != kind {
			continue
		}
		if a.Undone != "" {
			consec++
			if consec >= autoApplyConsecutiveUndoMax {
				c.tripAutoApplyBreaker(kind, fmt.Sprintf("连续撤销 %d 次", consec))
				return true
			}
			continue
		}
		break
	}

	// 2. Rolling 30-day negative feedback (Undos + wrong verdicts on auto-applied proposals).
	today := c.today()
	cutoff := addDays(today, -autoApplyWindowDays)
	neg := map[string]bool{}
	for i := appliedStart; i < len(c.St.S.Applied); i++ {
		a := c.St.S.Applied[i]
		if a == nil || a.Kind != kind || a.Undone == "" || a.Undone < cutoff {
			continue
		}
		ref := a.Proposal
		if ref == "" {
			ref = a.ID
		}
		neg[ref] = true
	}
	for i := propStart; i < len(c.St.S.Proposals); i++ {
		p := c.St.S.Proposals[i]
		if p == nil || p.Kind != kind || p.Verdict != "wrong" {
			continue
		}
		if p.Status != "auto" && p.ApplyLog == "" {
			continue
		}
		if p.Decided != "" && p.Decided < cutoff {
			continue
		}
		neg[p.ID] = true
	}
	if len(neg) >= autoApplyWindowUndoMax {
		c.tripAutoApplyBreaker(kind, fmt.Sprintf("近 %d 天撤销/标错 %d 次", autoApplyWindowDays, len(neg)))
		return true
	}
	return false
}

func (c *Curator) tripAutoApplyBreaker(kind, reason string) {
	if c.St.S.Cursors == nil {
		c.St.S.Cursors = map[string]string{}
	}
	c.St.S.Cursors[autoApplyBreakerKey(kind)] = fmt.Sprintf("tripped@%s|%s", c.today(), reason)
	c.logf("auto-apply circuit breaker tripped for %s: %s", kind, reason)
}

// AutoApplyTripped reports whether automatic application of kind is currently paused by the circuit breaker.
// Call with the store lock held.
func (c *Curator) AutoApplyTripped(kind string) bool {
	if c == nil || c.St == nil || c.St.S == nil {
		return false
	}
	if strings.HasPrefix(c.St.S.Cursors[autoApplyBreakerKey(kind)], "tripped@") {
		return true
	}
	return c.evaluateAutoApplyBreaker(kind)
}

// AutoApplyBreakerWarning returns a user-facing notice when kind's automatic writeback is paused by the breaker.
func (c *Curator) AutoApplyBreakerWarning(kind string) string {
	if c == nil || c.St == nil || c.St.S == nil {
		return ""
	}
	raw := c.St.S.Cursors[autoApplyBreakerKey(kind)]
	rest, ok := strings.CutPrefix(raw, "tripped@")
	if !ok {
		return ""
	}
	day, reason, _ := strings.Cut(rest, "|")
	if reason == "" {
		reason = "触发负反馈熔断"
	}
	return fmt.Sprintf("%s 自动写回已于 %s 暂停（%s），已切回手动确认", kind, day, reason)
}

// ResetAutoApplyBreaker clears a tripped circuit breaker for kind so future auto-apply runs may resume.
func (c *Curator) ResetAutoApplyBreaker(kind string) error {
	c.St.Lock()
	defer c.St.Unlock()
	if c.DailyInFlight() {
		// The daily pass's transaction keeps the state off the disk until its commit: a change now (and any write to
		// the hub it makes) could be lost against the state.
		return ErrBusy
	}
	releaseLedgers, lerr := c.holdLedgers(store.LedgerDomainApplied, store.LedgerDomainProposals)
	if lerr != nil {
		return lerr
	}
	defer releaseLedgers()
	if c.St.S.Cursors == nil {
		c.St.S.Cursors = map[string]string{}
	}
	c.St.S.Cursors[autoApplyBreakerKey(kind)] = fmt.Sprintf("reset@%s#%d#%d",
		c.today(), len(c.St.S.Applied), len(c.St.S.Proposals))
	return c.St.Save()
}

// proposeLedgerAction turns a deterministic ledger.RuleProposal into a deduplicated Tier 2 confirmation proposal.
// Call with the store lock held.
func (c *Curator) proposeLedgerAction(rp ledger.RuleProposal, e *entry.Entry) string {
	if c == nil || c.St == nil || c.St.S == nil || rp.RuleID == "" {
		return ""
	}
	kind := rp.Kind
	action := "confirm"
	switch rp.Kind {
	case ledger.PropRulePromoteHard:
		kind, action = "rule_promote_hard", "promote_hard"
	case ledger.PropRuleSharpen:
		kind, action = "rule_promote_hard", "sharpen"
	case ledger.PropGuardrailNew:
		kind, action = "guardrail_new", "confirm"
	case ledger.PropRuleDemote:
		kind, action = "rule_reconcile", "demote"
	case ledger.PropRuleReconcile:
		kind, action = "rule_reconcile", "demote"
		if len(rp.OtherIDs) > 0 {
			action = "merge"
		}
	default:
		return ""
	}
	eid := ""
	var ev []store.Evidence
	if e != nil {
		eid = e.ID
		for _, x := range c.St.S.EntryEvidence(e) {
			if q := c.St.S.QuoteOf(x); strings.TrimSpace(q) != "" && len(ev) < 3 {
				ev = append(ev, store.Evidence{Chat: x.Ref, Day: x.Day, N: x.N, Role: x.Role, Quote: q})
			}
		}
	}
	if len(ev) == 0 {
		for _, q := range rp.Quotes {
			if strings.TrimSpace(q) != "" {
				ev = append(ev, store.Evidence{Chat: "ledger/" + rp.RuleID, Day: rp.Day, Quote: q})
			}
		}
	}
	ch := Change{
		RuleID:     rp.RuleID,
		MergeRules: slices.Clone(rp.OtherIDs),
		EntryID:    eid,
		Action:     action,
	}
	title := strings.TrimSpace(rp.Title)
	if title == "" {
		title = ProposalKinds[kind].Title
	}
	p := c.propose(kind, title, strings.TrimSpace(rp.Detail), "ledger/"+rp.RuleID, ch, nil, ev, "")
	if p == nil {
		return ""
	}
	return p.ID
}

// ProposeLedgerActions turns a batch of deterministic ledger.RuleProposals into deduplicated Tier 2 proposals.
// Call with the store lock held.
func (c *Curator) ProposeLedgerActions(props []ledger.RuleProposal) int {
	if len(props) == 0 {
		return 0
	}
	releaseLedgers, lerr := c.holdLedgers(store.LedgerDomainProposals)
	if lerr != nil {
		return 0
	}
	defer releaseLedgers()
	n := 0
	for _, rp := range props {
		if c.proposeLedgerAction(rp, nil) != "" {
			n++
		}
	}
	return n
}

// proposePortraitFact enqueues a Tier 2 portrait_fact confirmation proposal (e.g. hypothesis seed or single self-statement).
func (c *Curator) proposePortraitFact(e *entry.Entry, ruleID, title, detail string) string {
	if c == nil || c.St == nil || c.St.S == nil || e == nil {
		return ""
	}
	if title == "" {
		title = "确认画像线索：" + e.Shown()
	}
	ch := Change{
		EntryID: e.ID,
		RuleID:  ruleID,
		Action:  "confirm",
	}
	p := c.propose("portrait_fact", title, detail, "entry/"+e.ID, ch, nil, nil, "")
	if p == nil {
		return ""
	}
	return p.ID
}

// HighLeveragePending returns up to limit (default HighLeverageWeeklyCap=5) pending Tier 2 high-leverage
// confirmation proposals ordered by priority (rule_promote_hard > guardrail_new > rule_reconcile > portrait_fact).
// Call with the store lock held.
func (c *Curator) HighLeveragePending(limit int) []*store.Proposal {
	if c == nil || c.St == nil || c.St.S == nil {
		return nil
	}
	if limit <= 0 {
		limit = HighLeverageWeeklyCap
	}
	var out []*store.Proposal
	for _, p := range c.St.S.Proposals {
		if p != nil && (p.Status == "pending" || p.Status == "later") && IsHighLeverageKind(p.Kind) {
			out = append(out, p)
		}
	}
	rank := func(kind string) int {
		switch kind {
		case "rule_promote_hard":
			return 0
		case "guardrail_new":
			return 1
		case "rule_reconcile":
			return 2
		case "portrait_fact":
			return 3
		default:
			return 4
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := rank(out[i].Kind), rank(out[j].Kind); ri != rj {
			return ri < rj
		}
		if out[i].Created != out[j].Created {
			return out[i].Created > out[j].Created
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// BatchAcceptHighLeverage confirms multiple Tier 2 high-leverage proposals in one step ("全部按建议放行").
// When ids is empty, it applies up to HighLeverageWeeklyCap pending Tier 2 proposals.
func (c *Curator) BatchAcceptHighLeverage(ctx context.Context, ids []string) (applied int, errs []string) {
	if len(ids) == 0 {
		c.St.Lock()
		if rel, lerr := c.holdLedgers(store.LedgerDomainProposals); lerr == nil {
			for _, p := range c.HighLeveragePending(HighLeverageWeeklyCap) {
				ids = append(ids, p.ID)
			}
			rel()
		}
		c.St.Unlock()
	}
	for _, id := range ids {
		c.St.Lock()
		rel, lerr := c.holdLedgers(store.LedgerDomainProposals)
		var eligible bool
		if lerr == nil {
			p := c.St.S.Proposal(id)
			eligible = p != nil && IsHighLeverageKind(p.Kind) && (p.Status == "pending" || p.Status == "later")
			rel()
		}
		c.St.Unlock()
		if !eligible {
			continue
		}
		if _, err := c.Decide(ctx, id, "accept", ""); err != nil {
			errs = append(errs, id+"："+err.Error())
			continue
		}
		applied++
	}
	return applied, errs
}

func (c *Curator) applyHighLeverage(p *store.Proposal, ch Change, run string, durable bool) error {
	today := c.today()
	now := c.stamp()
	switch p.Kind {
	case "portrait_fact":
		if ch.EntryID != "" {
			if e := c.St.S.Entries[ch.EntryID]; e != nil && !e.Deleted {
				e = c.mutateEntry(ch.EntryID)
				hadPrior := e.Claims != nil || len(e.Evidence) > 0 || e.Count > 0
				var claimsBase *entry.Claims
				var claimsSkip bool
				if hadPrior {
					claimsBase, _, claimsSkip = prepareHostClaimsForMutation(e, c.claimsReread)
				}
				if ch.TargetText != "" && e.User == nil {
					e.User = &entry.UserEdit{Text: ch.TargetText, At: now}
				}
				e.Status = entry.Stable
				e.StatusAt = today
				e.TrustLevel = entry.SeedTrustUserConfirmed
				if e.Clock == "" || e.Clock == entry.ClockEphemeral {
					e.Clock = entry.ClockDeclaration
				}
				proposalUnit := "proposal/" + p.ID
				addedEv := false
				if len(e.Evidence) == 0 {
					e.Evidence = append(e.Evidence, entry.Evidence{
						Source:    "seed",
						Ref:       proposalUnit,
						Day:       today,
						Who:       entry.WhoSelf,
						Role:      voice.RoleUser,
						Quote:     e.Shown(),
						Authority: entry.AuthUserConfirmedSeed,
					})
					addedEv = true
				}
				e.Verdicts = append(e.Verdicts, entry.Verdict{Mark: "right", At: now, By: "user", Note: "proposal:" + p.ID})
				recountOwn(e)
				if addedEv {
					updateEntryClaimsAfterProposalEvidence(e, proposalUnit, claimsBase, hadPrior, claimsSkip)
				}
				e.Updated = now
				c.commitFullAt(entry.EvUser, e, p.ID, "portrait_fact confirmed", run, now)
			}
		}
		if ch.RuleID != "" {
			ls := c.loadLedger()
			if ch.TargetText != "" {
				ls.EditRuleText(ch.RuleID, ch.TargetText, today)
			}
			if ls.ConfirmRule(ch.RuleID, "user", today, false) {
				c.saveLedger(ls, !durable)
			}
		}
	case "guardrail_new":
		if ch.RuleID != "" {
			ls := c.loadLedger()
			if ch.TargetText != "" {
				ls.EditRuleText(ch.RuleID, ch.TargetText, today)
			}
			if ls.ConfirmRule(ch.RuleID, "user", today, false) {
				if r := ls.Resolve(ch.RuleID); r != nil && r.Kind == ledger.KindGuardrail &&
					len(r.Categories) == 0 && len(entry.PayloadCategories(entry.Persona, r.Text)) == 0 {
					r.GuardrailExempt = true
				}
				c.saveLedger(ls, !durable)
			}
		}
		if ch.EntryID != "" {
			if e := c.St.S.Entries[ch.EntryID]; e != nil && !e.Deleted {
				e = c.mutateEntry(ch.EntryID)
				hadPrior := e.Claims != nil || len(e.Evidence) > 0 || e.Count > 0
				var claimsBase *entry.Claims
				var claimsSkip bool
				if hadPrior {
					claimsBase, _, claimsSkip = prepareHostClaimsForMutation(e, c.claimsReread)
				}
				if ch.TargetText != "" && e.User == nil {
					e.User = &entry.UserEdit{Text: ch.TargetText, At: now}
				}
				e.Status = entry.Stable
				e.StatusAt = today
				e.TrustLevel = entry.SeedTrustUserConfirmed
				e.Clock = entry.ClockGuardrail
				if len(e.Cats()) == 0 && len(entry.PayloadCategories(entry.Persona, e.Shown())) == 0 {
					e.GuardrailExempt = true
					e.Flags = appendFlag(e.Flags, entry.FlagGuardrailExempt)
				}
				proposalUnit := "proposal/" + p.ID
				addedEv := false
				if len(e.Evidence) == 0 {
					e.Evidence = append(e.Evidence, entry.Evidence{
						Source:    "seed",
						Ref:       proposalUnit,
						Day:       today,
						Who:       entry.WhoSelf,
						Role:      voice.RoleUser,
						Quote:     e.Shown(),
						Authority: entry.AuthUserConfirmedSeed,
					})
					addedEv = true
				}
				e.Verdicts = append(e.Verdicts, entry.Verdict{Mark: "right", At: now, By: "user", Note: "proposal:" + p.ID})
				recountOwn(e)
				if addedEv {
					updateEntryClaimsAfterProposalEvidence(e, proposalUnit, claimsBase, hadPrior, claimsSkip)
				}
				e.Updated = now
				c.commitFullAt(entry.EvUser, e, p.ID, "guardrail confirmed", run, now)
			}
		}
	case "rule_promote_hard":
		if ch.RuleID != "" {
			ls := c.loadLedger()
			if ch.TargetText != "" {
				ls.EditRuleText(ch.RuleID, ch.TargetText, today)
			}
			if ls.PromoteHard(ch.RuleID, ledger.HardUserConfirmed, today) {
				c.saveLedger(ls, !durable)
			}
		}
		if ch.EntryID != "" {
			if e := c.St.S.Entries[ch.EntryID]; e != nil && !e.Deleted {
				e = c.mutateEntry(ch.EntryID)
				e.Status = entry.Stable
				e.StatusAt = today
				e.Pinned = true
				e.Clock = entry.ClockGuardrail
				e.TrustLevel = entry.SeedTrustUserConfirmed
				if e.Seed != nil {
					e.Seed.Hard = true
				}
				e.Verdicts = append(e.Verdicts, entry.Verdict{Mark: "right", At: now, By: "user", Note: "proposal:" + p.ID})
				recountOwn(e)
				e.Updated = now
				c.commitFullAt(entry.EvUser, e, p.ID, "rule promoted hard", run, now)
			}
		}
	case "rule_reconcile":
		if ch.RuleID != "" {
			ls := c.loadLedger()
			changed := false
			switch {
			case ch.Action == "merge" && len(ch.MergeRules) > 0:
				if err := ls.MergeRules(ch.RuleID, ch.MergeRules, ch.TargetText, "", "", nil, today); err != nil {
					return err
				}
				changed = true
			default:
				changed = ls.DemoteRule(ch.RuleID, today)
			}
			if changed {
				c.saveLedger(ls, !durable)
			}
		}
	}
	return nil
}

func (c *Curator) rejectHighLeverage(p *store.Proposal) {
	if p == nil || (p.Kind != "portrait_fact" && p.Kind != "guardrail_new") {
		return
	}
	var ch Change
	if json.Unmarshal(p.Change, &ch) != nil {
		return
	}
	today := c.today()
	now := c.stamp()
	if ch.EntryID != "" {
		if e := c.St.S.Entries[ch.EntryID]; e != nil && !e.Deleted && e.Status == entry.Candidate && !entry.IsTrueUserOwned(e) {
			e = c.mutateEntry(ch.EntryID)
			e.Status = entry.Retired
			e.StatusAt = today
			e.Updated = now
			c.commitFullAt(entry.EvUser, e, p.ID, "hypothesis rejected", "manual", now)
		}
	}
	if ch.RuleID != "" {
		ls := c.loadLedger()
		if r := ls.Resolve(ch.RuleID); r != nil && r.Status == ledger.StatusProposed && !r.UserEdited {
			if ls.RetireRule(r.ID, today) {
				c.saveLedger(ls, false)
			}
		}
	}
}
