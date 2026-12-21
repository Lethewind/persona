package assistant

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Merging rows by hand (#6480, docs/assistant/inbox.md "Merge rows"). The grouping model sometimes splits one matter into
// several rows; the user picks them in Select and merges them. The newest row survives and stands for all of them:
//
//   - the others become its members: hidden from every list (`merged_into`), not open as far as triage, the AI twin and
//     the counts go (InboxItem.open is false for them), but still collected into by their own source, so the survivor
//     reads them: a new message in a member's thread reopens the survivor with it (followMerged, after each round);
//   - the survivor lists its members (`merged_from`: id, source, title; a reply picks one of them), takes the highest tier,
//     the members' counts, and their chain entries by time, headed by "Merged from N rows";
//   - Undo gives the members their rows back (a message that came meanwhile stays in the row it came into).
//
// The survivor keeps its own processing conversation; a member's conversation stays with the member, its entries in the
// chain. A link or push naming a member opens the survivor (GET /api/v1/inbox/{id}).

// InboxMergeRef is the wire shape kept in assistantwire.
type InboxMergeRef = assistantwire.InboxMergeRef

func inboxVisibilityRefUnion(groups ...[]InboxMergeRef) []InboxMergeRef {
	return inboxview.VisibilityRefUnion(groups...)
}

func tierRank(t string) int { return inboxview.TierRank(t) }

const (
	mergeMax    = 20 // rows one merge takes
	mergeCtxMax = 6000
)

// merge makes the newest of items the survivor of all of them and returns it and the rows it took (their own members
// too). Under b.mu; the caller has checked that every item is open and not a member.
func (b *inboxBook) merge(items []*InboxItem, now time.Time) (*InboxItem, []*InboxItem) {
	sv := items[0]
	for _, it := range items[1:] {
		if newerItem(it, sv) {
			sv = it
		}
	}
	return b.mergeReleaseMembers(items, now, sv)
}

// mergeReleaseMembers uses the ordinary merge machinery with a stable survivor.
func (b *inboxBook) mergeReleaseMembers(items []*InboxItem, now time.Time, sv *InboxItem) (*InboxItem, []*InboxItem) {
	var took []*InboxItem
	var entries []InboxChainEntry
	if sv.ReplyInstruction == nil {
		// Upgrade legacy chain-only provenance before resequencing and trimming can discard it.
		sv.ReplyInstruction = chainReplyInstruction(sv.Chain)
	}
	for _, it := range items {
		if it == sv {
			continue
		}
		took = append(took, it)
		for _, ref := range it.MergedFrom { // a survivor merged again: its members follow it
			if m := b.items[ref.ID]; m != nil && m.MergedInto == it.ID {
				b.mergeMember(m, sv.ID)
				took = append(took, m)
				sv.MergedFrom = append(sv.MergedFrom, ref)
			}
		}
		// A later Undo can reopen this old survivor with its member text still in Context. Preserve that text's
		// provenance before dropping the member refs, including for survivors merged before the durable fields existed.
		it.ReplyContentSources = replyPolicySourceUnion(replyPolicySourceSet(it))
		it.ReplyContextTruncated = replyPolicyContextTruncated(it)
		it.VisibilityContentRefs = inboxVisibilityRefUnion(it.VisibilityContentRefs, it.MergedFrom)
		it.MergedFrom = nil
		b.mergeMember(it, sv.ID)
		sv.MergedFrom = append(sv.MergedFrom, InboxMergeRef{ID: it.ID, Source: it.Source, AccountName: it.AccountName, Title: it.Title})
		sv.VisibilityContentRefs = inboxVisibilityRefUnion(sv.VisibilityContentRefs, sv.MergedFrom, it.VisibilityContentRefs)
		sv.ReplyContentSources = replyPolicySourceUnion(replyPolicySourceSet(sv), replyPolicySourceSet(it))
		sv.ReplyContextTruncated = replyPolicyContextTruncated(sv) || replyPolicyContextTruncated(it)
		sv.Count += it.Count
		if it.StartedAt.Before(sv.StartedAt) {
			sv.StartedAt = it.StartedAt
		}
		if it.Context != "" && it.Context != sv.Context {
			combined := sv.Context + "\n\n" + it.Context
			sv.Context = clipRunesTo(combined, mergeCtxMax)
			sv.ReplyContextTruncated = sv.ReplyContextTruncated || sv.Context != combined
		}
		entries = append(entries, listedChain(it)...)
	}
	if sv.PreMergeTier == "" {
		sv.PreMergeTier = sv.Tier + "|" // the "|" tells an untriaged row from one with nothing recorded
	}
	for _, it := range took {
		if tierRank(it.Tier) > tierRank(sv.Tier) {
			sv.Tier, sv.Reason = it.Tier, it.Reason
		}
		sv.Urgent = sv.Urgent || it.Urgent
	}
	// The members' chain entries join the survivor's by time; "Merged from N rows" comes last.
	if len(sv.Chain) == 0 {
		sv.Chain = synthesizedChain(b.userLang(), sv)
		sv.ChainSeq = len(sv.Chain)
	}
	all := append(slices.Clone(sv.Chain), entries...)
	slices.SortStableFunc(all, func(x, y InboxChainEntry) int { return x.At.Compare(y.At) })
	sv.Chain = nil
	for _, e := range all {
		sv.ChainSeq++
		e.ID = "c" + strconv.Itoa(sv.ChainSeq)
		sv.Chain = append(sv.Chain, e)
	}
	if n := len(sv.Chain); n > chainMax {
		sv.Chain = slices.Clone(sv.Chain[n-chainMax:])
	}
	b.chainAdd(sv, InboxChainEntry{Kind: ChainMerged, At: now.UTC(),
		Text: i18n.T(b.userLang(), "assistant-inbox_chain.merged_from", i18n.Args{"n": len(sv.MergedFrom) + 1})})
	sv.Read = false
	sv.TriagedAt, sv.RuleOf = "", "" // the merged row is judged again, with the members' text
	resetReplyPolicyClassification(sv)
	return sv, took
}

// liftMerged keeps a survivor's tier at the highest of the rows it stands for: its own before the merge and its members'
// now. A model's verdict on the merged row (triage) or a member's tier that moved since the merge never lowers it; the
// verdict still supplies the summary. The reason of the row the tier came from goes with it, and urgency with an action
// tier. Under b.mu; it reports whether it changed anything.
func (b *inboxBook) liftMerged(sv *InboxItem) bool {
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
	if urgent && sv.Tier == TierAction && !sv.Urgent {
		sv.Urgent, changed = true, true
	}
	return changed
}

// replaceContextKeepingMergedMembers installs a survivor-only refresh without discarding text that still belongs to
// its members. Member evidence goes first so clipping cannot silently remove it; any clipping remains fail closed.
// Under b.mu.
func (b *inboxBook) replaceContextKeepingMergedMembers(it *InboxItem, context string) {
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
	it.Context = clipRunesTo(combined, mergeCtxMax)
	it.ReplyContextTruncated = it.ReplyContextTruncated || it.Context != combined
	resetReplyPolicyClassification(it)
}

// Only the member loses its turn. Keep its draft and receipts for Undo;
// a merge does not settle tasks or stop a downstream Agent.
func (b *inboxBook) mergeMember(it *InboxItem, survivor string) {
	if a := it.Agent; a != nil && it.open() {
		b.closing.Begin(it, inboxConversationRunning(it))
		if a.SessionID != "" {
			b.closing.Stage(it, inboxautoagent.NewHardBrakeTarget(it.ID, "merged", a.MachineID, a.SessionID, "", ""))
		}
	}
	it.detachTurn()
	it.retireTurn(false)
	it.MergedInto = survivor
}

// unmerge gives the members of survivor sv their rows back. Under b.mu. It returns the rows that changed.
func (b *inboxBook) unmerge(sv *InboxItem, now time.Time) []*InboxItem {
	out := []*InboxItem{sv}
	for _, ref := range sv.MergedFrom {
		m := b.items[ref.ID]
		if m == nil || m.MergedInto != sv.ID {
			continue
		}
		m.retireTurn(true)
		m.MergedInto = ""
		restoreMergeTitle(m) // a row that was itself a merged row's survivor: its own title comes back too
		sv.Count = max(sv.Count-m.Count, 1)
		out = append(out, m)
	}
	// Rows merged before the durable fields existed still carry their member text. Capture both boundaries before
	// dropping MergedFrom, or Undo would make that retained text look like an unmerged, fully classified survivor.
	sv.ReplyContentSources = replyPolicySourceUnion(replyPolicySourceSet(sv))
	sv.ReplyContextTruncated = replyPolicyContextTruncated(sv)
	sv.VisibilityContentRefs = inboxVisibilityRefUnion(sv.VisibilityContentRefs, sv.MergedFrom)
	sv.MergedFrom = nil
	if t := sv.PreMergeTier; t != "" {
		sv.Tier = t[:len(t)-1]
		sv.PreMergeTier = ""
	}
	sv.TriagedAt, sv.RuleOf = "", ""
	// Undo restores rows, not the survivor's original Context: member text and its source/truncation boundary remain.
	resetReplyPolicyClassification(sv)
	restoreMergeTitle(sv)
	b.chainAdd(sv, InboxChainEntry{Kind: ChainMerged, At: now.UTC(), Text: i18n.T(b.userLang(), "assistant-inbox_chain.unmerged")})
	return out
}

// followMerged reads what a round brought into members into their survivors: the survivor takes the newer message,
// reopens, and is judged again. A member whose survivor is gone is let go (its row shows again). Under b.mu; it
// returns changed with the survivors added.
func (b *inboxBook) followMerged(changed []*InboxItem, now time.Time) []*InboxItem {
	// A round can advance several members of one survivor. Apply them oldest-first, and compare each with the
	// survivor's timestamp at the start of that survivor's round rather than with a sibling update just applied.
	members := slices.Clone(changed)
	slices.SortStableFunc(members, func(x, y *InboxItem) int { return x.UpdatedAt.Compare(y.UpdatedAt) })
	roundStart := map[*InboxItem]time.Time{}
	for _, it := range members {
		advanced := it.receivedInCollection
		it.receivedInCollection = false
		if it.MergedInto == "" {
			continue
		}
		sv := b.items[it.MergedInto]
		if sv == nil || sv.MergedInto != "" {
			it.retireTurn(true)
			it.MergedInto = ""
			continue
		}
		baseline, seen := roundStart[sv]
		if !seen {
			baseline = sv.UpdatedAt
			roundStart[sv] = baseline
		}
		// noteReceived proves that this member advanced in this collection. The timestamp fallback preserves the direct
		// followMerged callers' behavior for older/manual updates, but must not suppress a genuinely new, older member event.
		// A survivor changing in the same round is not member advancement: migrated account adoption also changes both rows.
		// Metadata can still change on a member whose current move has a cursor alias.
		if !advanced && (it.LastAlias != "" || !it.UpdatedAt.After(baseline)) {
			continue
		}
		b.roundWrite(sv)
		if it.UpdatedAt.After(sv.UpdatedAt) {
			sv.UpdatedAt, sv.Preview, sv.Sender = it.UpdatedAt, it.sourcePreview(), it.Sender
		}
		if sv.DoneAt == nil {
			sv.Read = false
		}
		sv.Count++
		if sv.Connector == nil || sv.Connector.ReleaseEntity.Key() == "" {
			sv.reopen()
		}
		if tierRank(it.Tier) > tierRank(sv.Tier) {
			sv.Tier, sv.Reason = it.Tier, it.Reason
		}
		sv.ReplyContentSources = replyPolicySourceUnion(replyPolicySourceSet(sv), replyPolicySourceSet(it))
		sv.ReplyContextTruncated = replyPolicyContextTruncated(sv) || replyPolicyContextTruncated(it)
		if it.Context != "" {
			combined := it.Context + "\n\n" + sv.Context
			sv.Context = clipRunesTo(combined, mergeCtxMax)
			sv.ReplyContextTruncated = sv.ReplyContextTruncated || sv.Context != combined
		}
		sv.TriagedAt, sv.RuleOf = "", ""
		resetReplyPolicyClassification(sv)
		b.chainAdd(sv, InboxChainEntry{Kind: ChainReceived, At: it.UpdatedAt.UTC(), Count: 1, Sender: it.Sender, Via: it.Source,
			Link: firstLink(it), Text: receivedText(b.userLang(), it, 1, it.Sender)})
		if !containsItem(changed, sv) {
			changed = append(changed, sv)
		}
	}
	return changed
}

// releaseMembers lets go the members whose survivor left memory (done long ago). Under b.mu.
func (b *inboxBook) releaseMembers() []*InboxItem {
	var out []*InboxItem
	for _, it := range b.items {
		if it.MergedInto != "" && b.items[it.MergedInto] == nil {
			it.retireTurn(true)
			it.MergedInto = ""
			out = append(out, it)
		}
	}
	return out
}

type inboxMergeReply struct {
	// Item is the merged row as listed now; Members are the ids that went into it (gone from the list).
	Item    InboxItem       `json:"item"`
	Members []string        `json:"members"`
	Skipped []inboxBulkSkip `json:"skipped"`
	// Undo is the request body of POST /api/v1/inbox/merge/undo.
	Undo struct {
		ID string `json:"id"`
	} `json:"undo"`
}

// mergeInbox merges the targets: the ones gone, a member already, done, or changed since the list are skipped; fewer
// than two left merges nothing (errMergeNone).
func (s *Service) mergeInbox(ctx context.Context, targets []inboxBulkTarget, now time.Time) (inboxMergeReply, error) {
	b := &s.inbox
	out := inboxMergeReply{Members: []string{}, Skipped: []inboxBulkSkip{}}
	visCfg, allowed, extVis := inboxcontext.BulkVisibility(ctx)
	if !extVis {
		fullCfg, configErr := s.inboxConfigFresh(ctx)
		if configErr != nil {
			return out, configErr
		}
		visCfg = fullCfg.Visibility
	}
	b.saving.Lock()
	b.mu.Lock()
	var items []*InboxItem
	seen := map[string]bool{}
	for _, t := range targets {
		if seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		it, ok := b.items[t.ID]
		switch {
		case !ok:
			out.Skipped = append(out.Skipped, inboxBulkSkip{t.ID, bulkSkipMissing})
		case extVis && !inboxVisibilityWithMembersAllowedLocked(b, it, visCfg, allowed):
			out.Skipped = append(out.Skipped, inboxBulkSkip{t.ID, bulkSkipMissing})
		case !extVis && inboxVisibilityWithMembersExcludedLocked(b, it, visCfg):
			out.Skipped = append(out.Skipped, inboxBulkSkip{t.ID, bulkSkipChanged})
		case !it.open() || it.MergedInto != "" || b.filing[t.ID] != nil && b.holdsFiling(b.filing[t.ID]):
			out.Skipped = append(out.Skipped, inboxBulkSkip{t.ID, bulkSkipChanged})
		case t.Version != "" && t.Version != inboxVersion(it):
			out.Skipped = append(out.Skipped, inboxBulkSkip{t.ID, bulkSkipChanged})
		default:
			items = append(items, it)
		}
	}
	if len(items) < 2 {
		b.mu.Unlock()
		b.saving.Unlock()
		return out, errMergeNone
	}
	before := map[string]InboxItem{}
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
	sv, took := b.merge(items, now)
	changed := append([]*InboxItem{sv}, took...)
	applied := map[string][]byte{}
	for _, it := range changed {
		applied[it.ID] = itemState(it)
	}
	b.forgetListed(changed)
	b.mu.Unlock()
	failed := s.saveInboxRows(ctx, changed, nil, nil, func(failed map[string]bool) {
		if len(failed) == 0 {
			return
		}
		for _, it := range changed { // all or none: a merge half written would lose rows from the list
			if b.items[it.ID] == it && bytes.Equal(itemState(it), applied[it.ID]) {
				*it = before[it.ID]
			}
		}
		b.forgetListed(changed)
	}, before, false, nil)
	if len(failed) > 0 {
		return out, errMergeFailed
	}
	b.mu.Lock()
	out.Item = sv.listed()
	for _, m := range took {
		out.Members = append(out.Members, m.ID)
	}
	b.mu.Unlock()
	out.Undo.ID = sv.ID
	s.titleMerged(ctx, sv.ID) // the model's title for the whole row, when it answers (inbox_merge_title.go)
	return out, nil
}

var (
	errMergeNone   = i18n.ErrEnglish("inbox-errors.merge_none")
	errMergeFailed = i18n.ErrEnglish("inbox-errors.merge_failed")
)

func (s *Service) unmergeInbox(ctx context.Context, id string, now time.Time) ([]InboxItem, error) {
	b := &s.inbox
	b.mu.Lock()
	sv := b.items[id]
	if sv == nil || len(sv.MergedFrom) == 0 {
		b.mu.Unlock()
		return nil, errNoInboxItem
	}
	changed := b.unmerge(sv, now)
	b.forgetListed(changed)
	b.mu.Unlock()
	s.saveInbox(ctx, changed)
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]InboxItem, 0, len(changed))
	for _, it := range changed {
		out = append(out, it.listed())
	}
	return out, nil
}

func (s *Service) inboxMergeRoutes() {
	s.handle("POST /api/v1/inbox/merge", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxMerge(inboxVisGate(s), w, r,
			func(w http.ResponseWriter, r *http.Request) ([]inboxview.MergeItemTarget, bool) {
				return inboxview.DecodeMergeRequest(w, r, mergeMax, errBulkTooMany)
			},
			func(ctx context.Context, raw []inboxview.MergeItemTarget) (inboxMergeReply, error) {
				items := make([]inboxBulkTarget, len(raw))
				for i, t := range raw {
					items[i] = inboxBulkTarget{ID: t.ID(), Version: t.Version()}
				}
				return s.mergeInbox(ctx, items, time.Now())
			},
			func(err error) bool { return err == errMergeNone })
	})
	s.handle("POST /api/v1/inbox/merge/undo", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxUnmerge(inboxVisGate(s), w, r,
			func(w http.ResponseWriter, r *http.Request) (string, bool) {
				return inboxview.DecodeUnmergeRequest(w, r, errNoInboxItem)
			},
			func(_ context.Context, id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) bool {
				b := &s.inbox
				b.mu.Lock()
				defer b.mu.Unlock()
				sv := b.items[id]
				return sv == nil || inboxVisibilityWithMembersAllowedLocked(b, sv, visCfg, allowed)
			},
			func(ctx context.Context, id string) ([]InboxItem, error) {
				return s.unmergeInbox(ctx, id, time.Now())
			})
	})
	s.handle("GET /api/v1/inbox/groups", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxGroups(inboxVisGate(s), w, r, inboxview.ParseGroupQuery,
			func(
				q inboxview.GroupQuery, now time.Time,
				visCfg *assistantwire.InboxVisibilityConfig, providerAllowed map[string]bool,
			) assistantwire.InboxExternalGroupsReply {
				cutoff, b := now.Add(-inboxKeepDone), &s.inbox
				var rows []inboxview.GroupRow
				b.mu.Lock()
				dups := b.larkDuplicates(cutoff, b.listedDoneCut(cutoff, q.AllSources()), q.AllSources())
				for _, it := range b.items {
					if it == nil || it.MergedInto != "" || dups.hidden[it.ID] ||
						!inboxVisibilityAllowedLocked(b, it, visCfg, providerAllowed) {
						continue
					}
					if (!q.AllSources() && it.Connector != nil) ||
						(!it.open() && (!q.IncludeDone() || it.DoneAt.Before(cutoff))) {
						continue
					}
					var urls []string
					if it.Connector != nil {
						urls = inboxview.ConnectorGroupURLs(it.Connector.URL, it.Connector.OpenURL, it.Connector.Tags)
					}
					rows = append(rows, inboxview.NewGroupRow(
						assistantwire.ExternalInboxItemID(it.ID), it.Source, it.Kind, it.Title, it.Sender,
						it.Tier, firstNonEmpty(it.Summary, it.Preview), it.UpdatedAt, it.open(),
						assistantwire.TaskInboxVersion(inboxVersion(it)),
						slices.Clone(it.ExternalPath), urls, []string{it.Title, it.Summary, it.Preview},
					))
				}
				b.mu.Unlock()
				return assistantwire.InboxExternalGroupsReply{
					AsOf: now, Groups: inboxview.GroupByExternalRef(rows, q.Ref(), q.MinItems()),
				}
			})
	})
}
