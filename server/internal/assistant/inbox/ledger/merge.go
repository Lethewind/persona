package ledger

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Merging rows by hand: the newest row survives and stands for all of them; the others become its members. The whole
// batch is one transaction; a failed save restores each row whose state and generation still match the failed merge.

const mergeCtxMax = record.MergeCtxMax

func clipMergeContext(s string) string { return textfmt.ClipRunes(s, mergeCtxMax) }

func tierRank(t string) int { return inboxview.TierRank(t) }

func refUnion(groups ...[]assistantwire.InboxMergeRef) []assistantwire.InboxMergeRef {
	return inboxview.VisibilityRefUnion(groups...)
}

// Merge makes the newest of items the survivor and returns it and the rows it took (their own members too). The
// caller holds mu and has checked every item is open and not a member.
func (b *Book) Merge(items []*record.InboxItem, now time.Time) (Ref, []Ref) {
	sv, took := b.merge(items, now)
	return b.ref(sv), b.refs(took)
}

func (b *Book) merge(items []*record.InboxItem, now time.Time) (*record.InboxItem, []*record.InboxItem) {
	sv := items[0]
	for _, it := range items[1:] {
		if NewerItem(it, sv) {
			sv = it
		}
	}
	return b.mergeReleaseMembers(items, now, sv)
}

// MergeKeeping merges items into the named survivor instead of choosing the newest. The caller holds mu and has
// checked every item is open and not a member; sv must be one of items. It returns the survivor and the rows taken.
func (b *Book) MergeKeeping(items []*record.InboxItem, now time.Time, sv *record.InboxItem) (Ref, []Ref) {
	sv, took := b.mergeReleaseMembers(items, now, sv)
	return b.ref(sv), b.refs(took)
}

func (b *Book) mergeReleaseMembers(items []*record.InboxItem, now time.Time, sv *record.InboxItem) (*record.InboxItem, []*record.InboxItem) {
	sv.InvalidateExternalReview()
	var took []*record.InboxItem
	var entries []record.InboxChainEntry
	if sv.ReplyInstruction == nil {
		// Upgrade legacy chain-only provenance before resequencing and trimming can discard it.
		sv.ReplyInstruction = record.ChainReplyInstruction(sv.Chain)
	}
	for _, it := range items {
		if it == sv {
			continue
		}
		took = append(took, it)
		for _, ref := range it.MergedFrom { // a survivor merged again: its members follow it
			if m := b.items[ref.ID]; m != nil && m.MergedInto == it.ID {
				b.MergeMember(m, sv.ID)
				took = append(took, m)
				sv.MergedFrom = append(sv.MergedFrom, ref)
			}
		}
		// A later Undo can reopen this old survivor with its member text still in Context. Preserve that text's
		// provenance before dropping the member refs, including for survivors merged before the durable fields existed.
		it.ReplyContentSources = record.ReplyPolicySourceUnion(record.ReplyPolicySourceSet(it))
		it.ReplyContextTruncated = record.ReplyPolicyContextTruncated(it)
		it.VisibilityContentRefs = refUnion(it.VisibilityContentRefs, it.MergedFrom)
		it.MergedFrom = nil
		b.MergeMember(it, sv.ID)
		sv.MergedFrom = append(sv.MergedFrom, assistantwire.InboxMergeRef{ID: it.ID, Source: it.Source, AccountName: it.AccountName, Title: it.Title})
		sv.VisibilityContentRefs = refUnion(sv.VisibilityContentRefs, sv.MergedFrom, it.VisibilityContentRefs)
		sv.ReplyContentSources = record.ReplyPolicySourceUnion(record.ReplyPolicySourceSet(sv), record.ReplyPolicySourceSet(it))
		sv.ReplyContextTruncated = record.ReplyPolicyContextTruncated(sv) || record.ReplyPolicyContextTruncated(it)
		sv.Count += it.Count
		if it.StartedAt.Before(sv.StartedAt) {
			sv.StartedAt = it.StartedAt
		}
		// Trust follows the member's body regardless of whether the two bodies already match: a later context
		// refresh re-appends the member text via ReplaceContextKeepingMergedMembers.
		if it.Context != "" {
			sv.JoinTrust(it)
		}
		if it.Context != "" && it.Context != sv.Context {
			combined := sv.Context + "\n\n" + it.Context
			sv.Context = clipMergeContext(combined)
			sv.ReplyContextTruncated = sv.ReplyContextTruncated || sv.Context != combined
		}
		entries = append(entries, record.ListedChain(it)...)
	}
	if sv.PreMergeTier == "" {
		sv.PreMergeTier = sv.Tier + "|" // the "|" tells an unsorted row from one with nothing recorded
	}
	for _, it := range took {
		if tierRank(it.Tier) > tierRank(sv.Tier) {
			sv.Tier, sv.Reason = it.Tier, it.Reason
		}
		sv.Urgent = sv.Urgent || it.Urgent
	}
	if len(sv.Chain) == 0 {
		sv.Chain = record.SynthesizedChain(b.UserLang(), sv)
		sv.ChainSeq = len(sv.Chain)
	}
	all := append(slices.Clone(sv.Chain), entries...)
	slices.SortStableFunc(all, func(x, y record.InboxChainEntry) int { return x.At.Compare(y.At) })
	sv.Chain = nil
	for _, e := range all {
		sv.ChainSeq++
		e.ID = "c" + strconv.Itoa(sv.ChainSeq)
		sv.Chain = append(sv.Chain, e)
	}
	if n := len(sv.Chain); n > record.ChainMax {
		sv.Chain = slices.Clone(sv.Chain[n-record.ChainMax:])
	}
	b.ChainAdd(sv, record.InboxChainEntry{Kind: record.ChainMerged, At: now.UTC(),
		Text: i18n.T(b.UserLang(), "assistant-inbox_chain.merged_from", i18n.Args{"n": len(sv.MergedFrom) + 1})})
	sv.Read = false
	sv.ResetJudgment()
	sv.ClearReplyVerdict()
	return sv, took
}

// MergeMember only loses its turn. Keep its draft and receipts for Undo; a merge does not settle tasks or stop a
// downstream Agent. The caller holds mu.
func (b *Book) MergeMember(it *record.InboxItem, survivor string) {
	it.InvalidateExternalReview()
	if a := it.Agent; a != nil && it.Open() {
		b.closing.Begin(it, it.ConversationRunning())
		if a.SessionID != "" {
			b.closing.Stage(it, inboxautoagent.NewHardBrakeTarget(it.ID, "merged", a.MachineID, a.SessionID, "", ""))
		}
	}
	it.DetachTurn()
	it.RetireTurn(false)
	it.MergedInto = survivor
}

// stageMergeLocked snapshots, merges and stamps all participating items under mu.
func (b *Book) stageMergeLocked(items []*record.InboxItem, now time.Time) (sv *record.InboxItem, took, changed []*record.InboxItem, before map[string]record.InboxItem, applied map[string][]byte, gens map[string]uint64) {
	before = map[string]record.InboxItem{}
	for _, it := range items {
		before[it.ID] = *it
		it.MergedFrom = slices.Clone(it.MergedFrom)
		it.Chain = slices.Clone(it.Chain)
		for _, ref := range it.MergedFrom {
			if m := b.items[ref.ID]; m != nil {
				before[m.ID] = *m
			}
		}
	}
	sv, took = b.merge(items, now)
	changed = append([]*record.InboxItem{sv}, took...)
	applied, gens = make(map[string][]byte, len(changed)), make(map[string]uint64, len(changed))
	for _, it := range changed {
		applied[it.ID] = record.StateOf(it)
		gens[it.ID] = b.Touched(it.ID)
	}
	return sv, took, changed, before, applied, gens
}

// rollbackMergeLocked conditionally restores each merged item whose state and generation still match the failed merge.
func (b *Book) rollbackMergeLocked(changed []*record.InboxItem, before map[string]record.InboxItem, applied map[string][]byte, gens map[string]uint64) {
	for _, it := range changed {
		if b.holdsState(it, gens[it.ID], applied[it.ID]) {
			*it = before[it.ID]
			b.Touched(it.ID)
		}
	}
	b.ForgetListed(changed)
}

// Unmerge gives the members of survivor sv their rows back. It returns the rows that changed. The caller holds mu.
func (b *Book) Unmerge(sv *record.InboxItem, now time.Time) []Ref {
	return b.refs(b.unmerge(sv, now))
}

func (b *Book) unmerge(sv *record.InboxItem, now time.Time) []*record.InboxItem {
	sv.InvalidateExternalReview()
	out := []*record.InboxItem{sv}
	for _, ref := range sv.MergedFrom {
		m := b.items[ref.ID]
		if m == nil || m.MergedInto != sv.ID {
			continue
		}
		b.observeCardFiling(m)
		m.InvalidateExternalReview()
		m.RetireTurn(true)
		m.MergedInto = ""
		restoreMergeTitle(m)
		sv.Count = max(sv.Count-m.Count, 1)
		out = append(out, m)
	}
	// Rows merged before the durable fields existed still carry their member text. Capture both boundaries before
	// dropping MergedFrom, or Undo would make that retained text look like an unmerged, fully judged survivor.
	sv.ReplyContentSources = record.ReplyPolicySourceUnion(record.ReplyPolicySourceSet(sv))
	sv.ReplyContextTruncated = record.ReplyPolicyContextTruncated(sv)
	sv.VisibilityContentRefs = refUnion(sv.VisibilityContentRefs, sv.MergedFrom)
	sv.MergedFrom = nil
	if t := sv.PreMergeTier; t != "" {
		sv.Tier = t[:len(t)-1]
		sv.PreMergeTier = ""
	}
	sv.ResetJudgment()
	sv.ClearReplyVerdict()
	restoreMergeTitle(sv)
	b.ChainAdd(sv, record.InboxChainEntry{Kind: record.ChainMerged, At: now.UTC(),
		Text: i18n.T(b.UserLang(), "assistant-inbox_chain.unmerged")})
	return out
}

// LiftMerged keeps a survivor's tier at the highest of the rows it stands for. It reports whether it changed anything.
// The caller holds mu.
func (b *Book) LiftMerged(sv *record.InboxItem) bool {
	if len(sv.MergedFrom) == 0 {
		return false
	}
	tier, reason, urgent := "", "", false
	if t := strings.TrimSuffix(sv.PreMergeTier, "|"); t != "" {
		tier = t
	}
	for _, ref := range sv.MergedFrom {
		m := b.items[ref.ID]
		if m == nil || m.MergedInto != sv.ID {
			continue
		}
		if tierRank(m.Tier) > tierRank(tier) {
			tier, reason = m.Tier, m.Reason
		}
		urgent = urgent || m.Urgent
	}
	changed := false
	if tierRank(tier) > tierRank(sv.Tier) {
		sv.Tier, changed = tier, true
		if reason != "" {
			sv.Reason = reason
		}
	}
	if urgent && sv.Tier == "action" && !sv.Urgent {
		sv.Urgent, changed = true, true
	}
	return changed
}

// ReplaceContextKeepingMergedMembers installs a survivor-only refresh without discarding text that still belongs to its
// members. Member evidence goes first so clipping cannot silently remove it; any clipping fails closed. The caller holds mu.
func (b *Book) ReplaceContextKeepingMergedMembers(it *record.InboxItem, context string) {
	if len(it.MergedFrom) == 0 {
		it.Context = context
		return
	}
	members := make([]string, 0, len(it.MergedFrom))
	for _, ref := range it.MergedFrom {
		member := b.items[ref.ID]
		if member == nil || member.MergedInto != it.ID || member.Context == "" || strings.Contains(context, member.Context) {
			continue
		}
		members = append(members, member.Context)
	}
	if len(members) == 0 {
		it.Context = context
		return
	}
	combined := strings.Join(members, "\n\n") + "\n\n" + context
	it.Context = clipMergeContext(combined)
	it.ReplyContextTruncated = it.ReplyContextTruncated || it.Context != combined
	it.ClearReplyVerdict()
}

// FollowMerged reads what a round brought into members into their survivors. It returns changed with the survivors added.
// The caller holds mu.
func (b *Book) FollowMerged(changed []*record.InboxItem, now time.Time) []Ref {
	return b.refs(b.followMerged(changed, now))
}

func (b *Book) followMerged(changed []*record.InboxItem, now time.Time) []*record.InboxItem {
	// A round can advance several members of one survivor. Apply them oldest-first, and compare each with the
	// survivor's timestamp at the start of that survivor's round rather than with a sibling update just applied.
	members := slices.Clone(changed)
	slices.SortStableFunc(members, func(x, y *record.InboxItem) int { return x.UpdatedAt.Compare(y.UpdatedAt) })
	roundStart := map[*record.InboxItem]time.Time{}
	for _, it := range members {
		advanced := it.TakeReceived()
		if it.MergedInto == "" {
			continue
		}
		sv := b.items[it.MergedInto]
		if sv == nil || sv.MergedInto != "" {
			it.InvalidateExternalReview()
			it.RetireTurn(true)
			it.MergedInto = ""
			continue
		}
		baseline, seen := roundStart[sv]
		if !seen {
			baseline = sv.UpdatedAt
			roundStart[sv] = baseline
		}
		// TakeReceived proves that this member advanced in this collection. The timestamp fallback covers older and manual
		// updates, but must not suppress a genuinely new, older member event. A survivor changing in the same round is
		// not member advancement, and metadata can still change on a member whose current move has a cursor alias.
		if !advanced && (it.LastAlias != "" || !it.UpdatedAt.After(baseline)) {
			continue
		}
		b.RoundWrite(sv)
		sv.InvalidateExternalReview()
		if it.UpdatedAt.After(sv.UpdatedAt) {
			sv.UpdatedAt, sv.Preview, sv.Sender = it.UpdatedAt, it.SourcePreview(), it.Sender
		}
		if sv.DoneAt == nil {
			sv.Read = false
		}
		sv.Count++
		if sv.Connector == nil || sv.Connector.ReleaseEntity.Key() == "" {
			sv.Reopen()
		}
		if tierRank(it.Tier) > tierRank(sv.Tier) {
			sv.Tier, sv.Reason = it.Tier, it.Reason
		}
		sv.ReplyContentSources = record.ReplyPolicySourceUnion(record.ReplyPolicySourceSet(sv), record.ReplyPolicySourceSet(it))
		sv.ReplyContextTruncated = record.ReplyPolicyContextTruncated(sv) || record.ReplyPolicyContextTruncated(it)
		if it.Context != "" {
			sv.JoinTrust(it)
			combined := it.Context + "\n\n" + sv.Context
			sv.Context = clipMergeContext(combined)
			sv.ReplyContextTruncated = sv.ReplyContextTruncated || sv.Context != combined
		}
		sv.ResetJudgment()
		sv.ClearReplyVerdict()
		b.ChainAdd(sv, record.InboxChainEntry{Kind: record.ChainReceived, At: it.UpdatedAt.UTC(), Count: 1, Sender: it.Sender, Via: it.Source,
			Link: record.FirstLink(it), Text: record.ReceivedText(b.UserLang(), it, 1, it.Sender)})
		if !containsItem(changed, sv) {
			changed = append(changed, sv)
		}
	}
	return changed
}

// ReleaseMembers lets go the members whose survivor left memory. The caller holds mu.
func (b *Book) ReleaseMembers() []Ref {
	return b.refs(b.releaseMembers())
}

func (b *Book) releaseMembers() []*record.InboxItem {
	var out []*record.InboxItem
	for _, it := range b.items {
		if it.MergedInto != "" && b.items[it.MergedInto] == nil {
			it.InvalidateExternalReview()
			it.RetireTurn(true)
			it.MergedInto = ""
			out = append(out, it)
		}
	}
	return out
}

func containsItem(list []*record.InboxItem, it *record.InboxItem) bool {
	return slices.Contains(list, it)
}

// restoreMergeTitle puts a survivor's own title back on Undo, unless someone changed it since the model's. It is a
// one-row decision and lives with the record.
func restoreMergeTitle(sv *record.InboxItem) {
	if sv.MergeTitle != "" && sv.Title == sv.MergeTitle && sv.TitleBy == record.TitleByMerged {
		sv.Title, sv.TitleBy = sv.PreMergeTitle, sv.PreMergeTitleBy
	}
	sv.PreMergeTitle, sv.PreMergeTitleBy, sv.MergeTitle = "", "", ""
}
