package memorydream

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/outboundscan"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	memoryDreamStyleKey          = "assistant.memory_dream_style"
	memoryDreamStyleTimeout      = 90 * time.Second
	memoryDreamStyleInterval     = 24 * time.Hour
	memoryDreamStyleMinEdits     = 2
	memoryDreamStyleMaxEntities  = 5
	memoryDreamStyleMaxDiffs     = 12
	memoryDreamStyleLookbackDays = 90
)

type dreamStyleEditRow struct {
	ID                  int64
	Source              string
	Conversation        string
	ContactID           string
	ExtraAliases        []string
	AllowPersonFallback bool
	Before              string
	After               string
	OriginMachine       string
	OriginSession       string
	OriginExtension     string
	EditReason          proto.VoiceLintEditReason
	Lang                assistantwire.MemoryDreamProposalLang
	OriginKind          assistantwire.MemoryDreamRegressionOriginKind
	LintHits            *proto.VoiceLintReport
}

type dreamStyleEntityRef struct {
	Kind         assistantwire.MemoryDreamStyleEntityKind
	ID           string
	Key          string // "<kind>:<id>"
	Label        string
	CurrentStyle string
	Locked       bool
	PeerKeys     []string
}

type dreamStyleCandidate struct {
	Entity       dreamStyleEntityRef
	SeedSource   string
	SeedConv     string
	SeedContact  string
	AllowPerson  bool
	Rows         []dreamStyleEditRow // newest -> oldest as scanned
	MaxRowID     int64
	ExtraAliases map[string]bool
}

type dreamBoundaryBucket struct {
	pattern  assistantwire.MemoryDreamBoundaryPattern
	lang     assistantwire.MemoryDreamProposalLang
	rows     []dreamStyleEditRow
	maxRowID int64
}

// memoryDreamStyle classifies owner-edited approval sends into 4 deterministic buckets:
//  1. fact_or_polarity_fix -> anonymized offline regression pool (never enters tone/style)
//  2. action_boundary -> deduplicated global boundary proposal (never scoped to a single contact)
//  3. new_info_added -> ignored (watermark advances cleanly)
//  4. stable_tone_preference -> grouped by (entity, lang) at >= 2 edits into human-confirmed
//     compact before -> after few-shot proposals (never auto-writes KB communication_style).
func (s *Component) memoryDreamStyle(ctx context.Context) {
	h := s.host.Hello(ctx)
	if h.Assistant.Standby {
		return
	}
	st := s.host.Store()
	if st == nil {
		return
	}
	ledger, ok := st.(StyleSentStore)
	if !ok {
		return
	}
	b := s.host.Binding(ctx)
	if !b.dreaming {
		return
	}
	machine := b.mainMachine(ctx)
	if !s.host.SameMachine(machine, b.machine) {
		return
	}
	e, err := s.host.Knowledge().Get(ctx)
	if err != nil || e == nil || e.Store == nil || e.Store.ReadOnly() || !s.host.Knowledge().Writable(ctx) {
		return
	}

	var progress StyleProgress
	if _, err := st.Setting(ctx, memoryDreamStyleKey, &progress); err != nil {
		s.host.Logf("memory dreaming (style): read progress: %v", err)
		return
	}
	if !progress.CheckedAt.IsZero() && time.Since(progress.CheckedAt) < memoryDreamStyleInterval {
		return
	}

	inboxCfg, cfgErr := s.host.InboxConfigFresh(ctx)
	if cfgErr != nil {
		// Authorization boundary: unknown visibility policy must fail closed.
		return
	}
	visCfg := inboxCfg.Visibility

	cutoff := time.Now().UTC().AddDate(0, 0, -memoryDreamStyleLookbackDays)
	rows, okScan := ScanStyleSentRows(ctx, ledger, cutoff)
	if !okScan || len(rows) == 0 {
		return
	}
	var oldestScannedID int64
	for _, r := range rows {
		if r.ID > 0 && (oldestScannedID == 0 || r.ID < oldestScannedID) {
			oldestScannedID = r.ID
		}
	}

	var devices []assistantwire.Device
	devicesLoaded := false
	getDevices := func() []assistantwire.Device {
		if !devicesLoaded {
			devices = s.host.DeviceList(ctx)
			devicesLoaded = true
		}
		return devices
	}

	originCache := map[string]bool{}
	grouped := map[string]*dreamStyleCandidate{}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		parsed, ok := parseDreamStyleEditRow(row)
		if !ok {
			continue
		}
		if s.memoryDreamStyleOriginBlocked(ctx, parsed.OriginMachine, parsed.OriginSession, parsed.OriginExtension, visCfg, getDevices(), originCache) {
			continue
		}
		ref, ok := resolveDreamStyleEntity(e, parsed.Source, parsed.Conversation, parsed.ContactID, parsed.AllowPersonFallback)
		if !ok {
			continue
		}
		if parsed.ID <= MaxStyleWatermarkForLang(progress, ref.PeerKeys, parsed.Lang) {
			continue
		}
		cand := grouped[ref.Key]
		if cand == nil {
			cand = &dreamStyleCandidate{
				Entity:       ref,
				SeedSource:   parsed.Source,
				SeedConv:     parsed.Conversation,
				SeedContact:  parsed.ContactID,
				AllowPerson:  parsed.AllowPersonFallback,
				ExtraAliases: map[string]bool{},
			}
			grouped[ref.Key] = cand
		}
		cand.Rows = append(cand.Rows, parsed)
		if parsed.ID > cand.MaxRowID {
			cand.MaxRowID = parsed.ID
		}
		if parsed.Conversation != "" {
			cand.ExtraAliases[parsed.Conversation] = true
		}
		if parsed.ContactID != "" {
			cand.ExtraAliases[parsed.ContactID] = true
		}
		for _, alias := range parsed.ExtraAliases {
			if alias != "" {
				cand.ExtraAliases[alias] = true
			}
		}
	}
	if len(grouped) == 0 {
		return
	}

	candidates := make([]*dreamStyleCandidate, 0, len(grouped))
	for _, cand := range grouped {
		candidates = append(candidates, cand)
	}
	slices.SortStableFunc(candidates, func(a, b *dreamStyleCandidate) int {
		if c := cmp.Compare(b.MaxRowID, a.MaxRowID); c != 0 {
			return c
		}
		return cmp.Compare(a.Entity.Key, b.Entity.Key)
	})

	now := time.Now().UTC()
	var regressionBatch []assistantwire.MemoryDreamRegressionCase
	boundaryBuckets := map[assistantwire.MemoryDreamBoundaryPattern]*dreamBoundaryBucket{}
	wmUpdates := map[string]int64{}
	recordWM := func(key string, id int64) {
		if key != "" && id > wmUpdates[key] {
			wmUpdates[key] = id
		}
	}
	proposalCount := 0
	anyWork := false

	for _, cand := range candidates {
		if ctx.Err() != nil {
			return
		}
		verified, allowed := s.verifyDreamStyleEntity(ctx, e, cand, visCfg)
		if !allowed || verified.Key != cand.Entity.Key {
			continue
		}
		if verified.Locked {
			if s.memoryDreamCanCommit(ctx, b, machine) && s.host.Knowledge().Writable(ctx) {
				if err := ProposalsAt(st).DismissPendingForEntity(ctx, verified.Key); err != nil {
					s.host.Logf("memory dreaming (style): dismiss locked proposals for %s: %v", verified.Key, err)
				}
				recordWM(verified.Key, cand.MaxRowID)
				anyWork = true
			}
			continue
		}
		if verified.CurrentStyle != "" {
			if _, safeCur := ownerstyle.ProfileContentSafe(verified.CurrentStyle); !safeCur || !s.host.KBWriteAllowed(ctx, verified.CurrentStyle, "") {
				continue
			}
		}

		// Filter diffs through kbWriteCheckOf / exitPolicy chronologically (oldest -> newest).
		ordered := slices.Clone(cand.Rows)
		slices.Reverse(ordered)
		var cleanRows []dreamStyleEditRow
		for _, r := range ordered {
			if ctx.Err() != nil {
				return
			}
			if !s.host.KBWriteAllowed(ctx, r.Before+"\n"+r.After, r.OriginSession) {
				continue
			}
			cleanRows = append(cleanRows, r)
		}
		if len(cleanRows) == 0 {
			continue
		}

		toneByLang := map[assistantwire.MemoryDreamProposalLang][]dreamStyleEditRow{}
		nonToneByLang := map[assistantwire.MemoryDreamProposalLang][]int64{}
		for _, r := range cleanRows {
			cls, pattern, codes := outboundvoice.ClassifyDreamEditDiff(r.Before, r.After, r.EditReason, r.LintHits, proto.VoiceLintLang(r.Lang))
			switch cls {
			case assistantwire.MemoryDreamDiffClassFactOrPolarityFix:
				if reg, ok := BuildRegressionCase(r.ID, r.Before, r.After, r.Lang, r.OriginKind, r.EditReason, codes, now); ok {
					regressionBatch = append(regressionBatch, reg)
				}
				nonToneByLang[r.Lang] = append(nonToneByLang[r.Lang], r.ID)
			case assistantwire.MemoryDreamDiffClassActionBoundary:
				if r.ID > MaxGlobalBoundaryWatermark(progress, pattern) {
					bkt := boundaryBuckets[pattern]
					if bkt == nil {
						bkt = &dreamBoundaryBucket{pattern: pattern, lang: r.Lang}
						boundaryBuckets[pattern] = bkt
					}
					bkt.rows = append(bkt.rows, r)
					if r.ID > bkt.maxRowID {
						bkt.maxRowID = r.ID
					}
				} else {
					nonToneByLang[r.Lang] = append(nonToneByLang[r.Lang], r.ID)
				}
			case assistantwire.MemoryDreamDiffClassNewInfoAdded:
				nonToneByLang[r.Lang] = append(nonToneByLang[r.Lang], r.ID)
			case assistantwire.MemoryDreamDiffClassStableTonePreference:
				toneByLang[r.Lang] = append(toneByLang[r.Lang], r)
			}
		}

		// Track earliest unconsumed tone row per language so advancing non-tone watermarks never swallows it.
		minHeldByLang := map[assistantwire.MemoryDreamProposalLang]int64{}
		holdTone := func(lang assistantwire.MemoryDreamProposalLang, id int64) {
			if id > 0 && (minHeldByLang[lang] == 0 || id < minHeldByLang[lang]) {
				minHeldByLang[lang] = id
			}
		}
		allowWrite := func(after string) bool {
			_, safe := ownerstyle.ProfileContentSafe(after)
			return safe && s.host.KBWriteAllowed(ctx, after, "")
		}
		for _, lang := range slices.Sorted(maps.Keys(toneByLang)) {
			toneRows := toneByLang[lang]
			if len(toneRows) > memoryDreamStyleMaxDiffs {
				toneRows = toneRows[len(toneRows)-memoryDreamStyleMaxDiffs:]
			}
			if len(toneRows) < memoryDreamStyleMinEdits || proposalCount >= memoryDreamStyleMaxEntities {
				holdTone(lang, toneRows[0].ID)
				continue
			}
			if !s.memoryDreamCanCommit(ctx, b, machine) || !s.host.Knowledge().Writable(ctx) {
				return
			}
			revision, err := e.CommunicationStyleDreamRevision(string(verified.Kind), verified.ID, verified.CurrentStyle)
			if err != nil {
				holdTone(lang, toneRows[0].ID)
				continue
			}
			rawPairs := make([]assistantwire.MemoryDreamFewShotPair, len(toneRows))
			sentIDs := make([]int64, len(toneRows))
			var maxRowID int64
			for i, r := range toneRows {
				rawPairs[i] = assistantwire.MemoryDreamFewShotPair{Before: r.Before, After: r.After}
				sentIDs[i] = r.ID
				if r.ID > maxRowID {
					maxRowID = r.ID
				}
			}
			sources, allowedSrc := s.memoryDreamStyleSources(ctx, toneRows, visCfg, getDevices())
			if !allowedSrc {
				holdTone(lang, toneRows[0].ID)
				continue
			}
			rec, okRec := BuildEntityStyleProposal(
				verified.Key, verified.Label, verified.Kind, verified.ID, verified.CurrentStyle, revision,
				lang, rawPairs, sentIDs, sources,
				cand.SeedSource, cand.SeedConv, cand.SeedContact, cand.AllowPerson, slices.Sorted(maps.Keys(cand.ExtraAliases)),
				maxRowID, oldestScannedID, cutoff, now, randomHex(8), memoryDreamStyleMinEdits, allowWrite,
			)
			if !okRec {
				holdTone(lang, toneRows[0].ID)
				continue
			}
			if _, changed, err := ProposalsAt(st).UpsertPending(ctx, rec, allowWrite); err != nil {
				s.host.Logf("memory dreaming (style): enqueue proposal for %s: %v", verified.Key, err)
				return
			} else if changed {
				proposalCount++
				anyWork = true
			}
			holdTone(lang, toneRows[0].ID)
		}

		for _, lang := range slices.Sorted(maps.Keys(nonToneByLang)) {
			minHeld := minHeldByLang[lang]
			var safeWM int64
			for _, id := range nonToneByLang[lang] {
				if (minHeld == 0 || id < minHeld) && id > safeWM {
					safeWM = id
				}
			}
			if safeWM > 0 && s.memoryDreamCanCommit(ctx, b, machine) {
				recordWM(StyleLangWatermarkKey(verified.Key, lang), safeWM)
				anyWork = true
			}
		}
	}

	if !s.memoryDreamCanCommit(ctx, b, machine) {
		return
	}
	if len(regressionBatch) > 0 {
		added, err := RegressionPoolAt(st).Append(ctx, regressionBatch)
		if err != nil {
			s.host.Logf("memory dreaming (style): append regression pool: %v", err)
			return
		}
		if added > 0 {
			anyWork = true
		}
	}

	for _, pattern := range slices.Sorted(maps.Keys(boundaryBuckets)) {
		bkt := boundaryBuckets[pattern]
		rawPairs := make([]assistantwire.MemoryDreamFewShotPair, len(bkt.rows))
		sentIDs := make([]int64, len(bkt.rows))
		for i, r := range bkt.rows {
			rawPairs[i] = assistantwire.MemoryDreamFewShotPair{Before: r.Before, After: r.After}
			sentIDs[i] = r.ID
		}
		sources, allowedSrc := s.memoryDreamStyleSources(ctx, bkt.rows, visCfg, getDevices())
		if !allowedSrc {
			continue
		}
		changed, advanceWM, err := EnqueueGlobalBoundary(ctx, st, pattern, bkt.lang, rawPairs, sentIDs, sources, bkt.maxRowID, oldestScannedID, cutoff, now, randomHex(8))
		if err != nil {
			s.host.Logf("memory dreaming (style): enqueue global boundary %s: %v", pattern, err)
			return
		}
		if advanceWM {
			recordWM(GlobalBoundaryWatermarkKey(pattern), bkt.maxRowID)
		}
		if changed {
			anyWork = true
		}
	}

	if anyWork {
		if err := UpdateStyleProgressCAS(ctx, st, memoryDreamStyleKey, func(p *StyleProgress) bool {
			for key, id := range wmUpdates {
				SetStyleWatermark(p, key, id, now, oldestScannedID, cutoff)
			}
			if now.After(p.CheckedAt) {
				p.CheckedAt = now
			}
			return true
		}); err != nil {
			s.host.Logf("memory dreaming (style): checkpoint progress: %v", err)
		}
	}
}

func (c *Component) memoryDreamStyleSources(ctx context.Context, rows []dreamStyleEditRow, vis *assistantwire.InboxVisibilityConfig, devices []assistantwire.Device) ([]memoryDreamSource, bool) {
	origins := make(map[string]bool)
	seen := make(map[string]bool)
	var sources []memoryDreamSource
	for _, row := range rows {
		if c.memoryDreamStyleOriginBlocked(ctx, row.OriginMachine, row.OriginSession, row.OriginExtension, vis, devices, origins) {
			return nil, false
		}
		href := deeplink.ConversationOf(row.OriginSession, row.OriginMachine, c.host.ManagerID())
		if !seen[href] {
			seen[href] = true
			sources = append(sources, memoryDreamSource{Href: href, Kind: "conversation"})
		}
	}
	return sources, len(sources) > 0
}

func (c *Component) recoverMemoryDreamStyle(ctx context.Context, run Run, change Change) (memoryDreamState, memoryDreamReason, error) {
	if change.BoundaryPattern != "" {
		state, err := GlobalBoundariesAt(c.host.Store()).Receipt(ctx, change.BoundaryPattern, run.ID)
		if err != nil {
			return "", "", err
		}
		if state == Applied {
			return dreamChanged, "", nil
		}
		return dreamFailed, dreamInterrupted, nil
	}
	e, err := c.host.Knowledge().Get(ctx)
	if err != nil {
		return "", "", err
	}
	if e == nil {
		return "", "", kb.ErrReadOnly
	}
	state, err := e.CommunicationStyleDreamReceipt(string(change.StyleKind), string(change.StyleID), string(run.ID))
	if err != nil {
		return "", "", err
	}
	if state == kb.CommunicationStyleDreamApplied {
		return dreamChanged, "", nil
	}
	return dreamFailed, dreamInterrupted, nil
}

func (c *Component) undoMemoryDreamStyle(ctx context.Context, run Run, change Change) (WriteState, error) {
	if change.BoundaryPattern != "" {
		return GlobalBoundariesAt(c.host.Store()).Undo(ctx, change.BoundaryPattern, run.ID, change.Before, change.After)
	}
	if !c.host.Knowledge().Writable(ctx) {
		return "", kb.ErrReadOnly
	}
	e, err := c.host.Knowledge().Get(ctx)
	if err != nil {
		return "", err
	}
	state, err := e.UndoCommunicationStyleDream(string(change.StyleKind), string(change.StyleID), string(run.ID), change.Before, change.After)
	if err != nil {
		return "", err
	}
	switch state {
	case kb.CommunicationStyleDreamUndone:
		return Undone, nil
	case kb.CommunicationStyleDreamMissing:
		return Missing, nil
	default:
		return Conflict, nil
	}
}

// parseDreamStyleEditRow strictly validates one sent_as_user ledger row against the
// repository's actual write paths (outbound_messages.go and extmgr/sent_ledger.go:RecordNodeSent).
// Missing/corrupt JSON, non-delivered outcomes, bot identity, unedited sends, pure whitespace
// changes, placeholder/truncation pseudo-diffs, and deterministic PII all fail closed.
func parseDreamStyleEditRow(row db.SentAsUser) (dreamStyleEditRow, bool) {
	if row.ID <= 0 || row.RecalledAt != nil || outboundvoice.IsBotIdentitySend(row) {
		return dreamStyleEditRow{}, false
	}
	source := strings.TrimSpace(row.Connector)
	if source == "" || strings.TrimSpace(row.Text) == "" || len(row.LetThrough) == 0 || len(row.Target) == 0 || len(row.Origin) == 0 {
		return dreamStyleEditRow{}, false
	}

	var through struct {
		Kind       string  `json:"kind"`
		Outcome    *string `json:"outcome"`
		EditedFrom string  `json:"edited_from"`
		AnsweredBy string  `json:"answered_by"`
	}
	if json.Unmarshal(row.LetThrough, &through) != nil {
		return dreamStyleEditRow{}, false
	}
	if through.Kind != "card" || strings.TrimSpace(through.AnsweredBy) != "" || strings.TrimSpace(through.EditedFrom) == "" {
		return dreamStyleEditRow{}, false
	}

	var target struct {
		Chat           string          `json:"chat"`
		Conversation   string          `json:"conversation"`
		Thread         string          `json:"thread"`
		FeedID         string          `json:"feed_id"`
		ResolvedTarget string          `json:"resolved_target"`
		Channel        string          `json:"channel"`
		Identity       string          `json:"identity"`
		Connector      string          `json:"connector"`
		Method         string          `json:"method"`
		Path           string          `json:"path"`
		AccountID      string          `json:"account_id"`
		Recipient      json.RawMessage `json:"recipient"`
		To             json.RawMessage `json:"to"`
		Cc             json.RawMessage `json:"cc"`
		Bcc            json.RawMessage `json:"bcc"`
	}
	if json.Unmarshal(row.Target, &target) != nil {
		return dreamStyleEditRow{}, false
	}

	identity := strings.TrimSpace(target.Identity)
	if through.Outcome != nil {
		// outbound_messages.go path: outcome must be strictly "sent" (never pending,
		// already_delivered, failed_or_unknown, refused, unavailable) and identity must be "user".
		if strings.TrimSpace(*through.Outcome) != "sent" {
			return dreamStyleEditRow{}, false
		}
		if identity != "user" {
			return dreamStyleEditRow{}, false
		}
	} else {
		// extmgr/sent_ledger.go RecordNodeSent (lark.sent): recorded strictly after 2xx
		// delivery on the owner's gated API, without an outcome field and without bot identity.
		pathConv, okPath := NodeSentConversationMessagePath(target.Path)
		targetConv := strings.TrimSpace(target.Conversation)
		if source != connector.Lark ||
			strings.ToUpper(strings.TrimSpace(target.Method)) != "POST" ||
			!okPath ||
			targetConv == "" ||
			targetConv != pathConv {
			return dreamStyleEditRow{}, false
		}
		if identity != "" && identity != "user" {
			return dreamStyleEditRow{}, false
		}
	}

	var origin struct {
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
		Extension string `json:"extension"`
	}
	if json.Unmarshal(row.Origin, &origin) != nil {
		return dreamStyleEditRow{}, false
	}
	originMachine := strings.TrimSpace(origin.MachineID)
	originSession := strings.TrimSpace(origin.SessionID)
	originExt := strings.TrimSpace(origin.Extension)
	if originMachine == "" || originSession == "" || originExt != "" {
		return dreamStyleEditRow{}, false
	}

	before, after, okDiff := cleanDreamStyleDiffPair(through.EditedFrom, row.Text)
	if !okDiff {
		return dreamStyleEditRow{}, false
	}

	conv, contactID, aliases, allowPerson, okTarget := extractDreamStyleTarget(source, target.Chat, target.Conversation, target.Thread, target.FeedID, target.ResolvedTarget, target.Channel, target.AccountID, target.Recipient, target.To, target.Cc, target.Bcc)
	if !okTarget {
		return dreamStyleEditRow{}, false
	}

	return dreamStyleEditRow{
		ID:                  row.ID,
		Source:              source,
		Conversation:        conv,
		ContactID:           contactID,
		ExtraAliases:        aliases,
		AllowPersonFallback: allowPerson,
		Before:              before,
		After:               after,
		OriginMachine:       originMachine,
		OriginSession:       originSession,
		OriginExtension:     originExt,
		EditReason:          row.EditReason,
		Lang:                outboundvoice.DetectProposalLang(before, after, row.Lang),
		OriginKind:          ToRegressionOriginKind(row.OriginKind),
		LintHits:            outboundvoice.CloneLintReport(row.LintHits),
	}, true
}

func extractDreamStyleTarget(
	source, chat, conversation, thread, feedID, resolvedTarget, channel, accountID string,
	recipientRaw, toRaw, ccRaw, bccRaw json.RawMessage,
) (conv, contactID string, aliases []string, allowPerson bool, ok bool) {
	seen := map[string]bool{}
	addAlias := func(raw string) {
		v := strings.TrimSpace(raw)
		if v == "" {
			return
		}
		if !seen[v] {
			seen[v] = true
			aliases = append(aliases, v)
		}
		if s := outboundvoice.MessageTarget(v); s != "" && !seen[s] {
			seen[s] = true
			aliases = append(aliases, s)
		}
		if f, ok := outboundvoice.LarkChatFeed(v); ok && !seen[f] {
			seen[f] = true
			aliases = append(aliases, f)
		}
	}
	for _, raw := range []string{chat, conversation, thread, feedID, resolvedTarget, channel} {
		addAlias(raw)
	}

	toList := DecodeStringOrList(toRaw)
	ccList := DecodeStringOrList(ccRaw)
	bccList := DecodeStringOrList(bccRaw)
	recList := DecodeStringOrList(recipientRaw)
	for _, list := range [][]string{toList, ccList, bccList, recList} {
		for _, item := range list {
			addAlias(item)
		}
	}

	primary := strings.TrimSpace(chat)
	if primary == "" {
		primary = strings.TrimSpace(conversation)
	}
	if primary == "" {
		primary = strings.TrimSpace(thread)
	}

	if source == "mail" {
		multiRecipient := len(toList) > 1 || len(ccList) > 0 || len(bccList) > 0 || len(recList) > 1
		if multiRecipient {
			return "", "", nil, false, false
		}
		if primary == "" {
			switch {
			case len(toList) == 1:
				primary = toList[0]
			case len(recList) == 1:
				primary = recList[0]
			}
		}
		if primary == "" {
			return "", "", nil, false, false
		}
		norm := ownerstyle.NormalizeTarget(source, primary)
		if norm.Empty() {
			return "", "", nil, false, false
		}
		acct := strings.TrimSpace(accountID)
		lowerConv := strings.ToLower(norm.Conversation)
		convOut := norm.Conversation
		emailOut := ""
		if strings.Contains(lowerConv, "@") {
			if acct != "" {
				prefix := strings.ToLower(acct) + "-"
				if rest, hadPrefix := strings.CutPrefix(lowerConv, prefix); hadPrefix {
					emailOut = rest
				} else {
					emailOut = lowerConv
					convOut = acct + "-" + lowerConv
					addAlias(convOut)
				}
			} else {
				emailOut = lowerConv
			}
			if emailOut != "" {
				addAlias(emailOut)
			}
		}
		allowPerson = !multiRecipient && emailOut != ""
		return convOut, emailOut, aliases, allowPerson, true
	}

	if primary == "" {
		return "", "", nil, false, false
	}
	norm := ownerstyle.NormalizeTarget(source, primary)
	if norm.Empty() {
		return "", "", nil, false, false
	}
	// Only an explicit Lark user open_id (ou_*) is an unambiguous 1:1 direct contact
	// without an existing kb.Chat. Never treat oc_* or numeric feed IDs as Person targets.
	allowPerson = ownerstyle.IsLarkFamilySource(norm.Source) && strings.HasPrefix(norm.Conversation, "ou_")
	if allowPerson {
		contactID = norm.Conversation
	}
	return norm.Conversation, contactID, aliases, allowPerson, true
}

func isDreamStyleNoisePayload(s string) bool {
	return outboundvoice.IsStyleNoisePayload(s, func(raw string) bool {
		blocks, nonFenced := ownerstyle.SplitToneFencedBlocks(raw)
		if ownerstyle.StartsWithToneFence(raw) && len(blocks) == 0 {
			return false
		}
		if len(blocks) == 0 {
			return true
		}
		prose := strings.TrimSpace(strings.Join(nonFenced, " "))
		return utf8.RuneCountInString(prose) >= 10 && ownerstyle.ContainsLetter(prose)
	})
}

func cleanDreamStyleDiffSide(raw string) string {
	s := outboundvoice.StripUnsafeToneControls(outboundvoice.NormalizeToneNewlines(raw))
	rawLines := strings.Split(s, "\n")
	out := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		compact := strings.Join(strings.Fields(line), " ")
		if compact == "" {
			continue
		}
		out = append(out, compact)
	}
	return strings.Join(out, "\n")
}

func cleanDreamStyleDiffPair(rawBefore, rawAfter string) (before, after string, ok bool) {
	if !utf8.ValidString(rawBefore) || !utf8.ValidString(rawAfter) {
		return "", "", false
	}
	before = cleanDreamStyleDiffSide(rawBefore)
	after = cleanDreamStyleDiffSide(rawAfter)
	if before == "" || after == "" {
		return "", "", false
	}
	normBefore := strings.Join(strings.Fields(before), " ")
	normAfter := strings.Join(strings.Fields(after), " ")
	if normBefore == "" || normAfter == "" || normBefore == normAfter {
		return "", "", false
	}
	if IsStyleTruncationPseudoDiff(rawBefore, rawAfter, normBefore, normAfter, ownerstyle.ClippedMinRune) {
		return "", "", false
	}

	strippedBefore := strings.Join(strings.Fields(outboundvoice.StripStyleAttachments(before)), " ")
	strippedAfter := strings.Join(strings.Fields(outboundvoice.StripStyleAttachments(after)), " ")
	if utf8.RuneCountInString(strippedBefore) < ownerstyle.MinSampleRunes || !ownerstyle.ContainsLetter(strippedBefore) ||
		utf8.RuneCountInString(strippedAfter) < ownerstyle.MinSampleRunes || !ownerstyle.ContainsLetter(strippedAfter) {
		return "", "", false
	}
	if strippedBefore == strippedAfter {
		return "", "", false
	}
	if isDreamStyleNoisePayload(after) || isDreamStyleNoisePayload(before) {
		return "", "", false
	}
	if kb.PrivateProfileLine(before) || kb.PrivateProfileLine(after) {
		return "", "", false
	}
	if outboundscan.HasSignal(NormalizeStylePrivacyText(before)) ||
		outboundscan.HasSignal(NormalizeStylePrivacyText(after)) {
		return "", "", false
	}
	return before, after, true
}

// memoryDreamStyleOriginBlocked enforces fail-closed origin session isolation (checkDreamStyleOriginBlocked) for
// one sent row's origin, an extension's always blocked, remembering each session's answer in cache.
func (c *Component) memoryDreamStyleOriginBlocked(
	ctx context.Context,
	machine, session, ext string,
	visCfg *assistantwire.InboxVisibilityConfig,
	devices []assistantwire.Device,
	cache map[string]bool,
) bool {
	if machine == "" || session == "" || ext != "" {
		return true
	}
	cacheKey := machine + "\x00" + session
	if blocked, ok := cache[cacheKey]; ok {
		return blocked
	}
	blocked := c.host.OriginBlocked(ctx, machine, session, visCfg, devices)
	cache[cacheKey] = blocked
	return blocked
}

// resolveDreamStyleEntity maps (source, conversation) to an existing canonical KB chat
// (preferring exact/crosswalked kb.Chat) or, strictly when no kb.Chat exists and
// allowPersonFallback is true, an unambiguous existing kb.Person. Never creates entities.
func resolveDreamStyleEntity(e *kb.Engine, source, conv, contactID string, allowPersonFallback bool) (dreamStyleEntityRef, bool) {
	if e == nil || e.Store == nil || source == "" || conv == "" {
		return dreamStyleEntityRef{}, false
	}
	target := ownerstyle.Target{Source: source, Conversation: conv, IsDirect: allowPersonFallback}
	if allowPersonFallback {
		if contactID != "" {
			target.ContactID = contactID
		} else {
			target.ContactID = conv
		}
	}
	chats, okChats := ownerstyle.ResolveChats(e, target)
	if !okChats {
		return dreamStyleEntityRef{}, false
	}
	if len(chats) > 0 {
		// Sort deterministically by chat ID so crosswalked peers (e.g. lark-f_cw and
		// larksync-oc_cw) always collapse onto the exact same canonical entity key
		// regardless of which source recorded a given edit row.
		sort.Slice(chats, func(i, j int) bool { return chats[i].ID < chats[j].ID })
		hasGroup, hasNonGroup := false, false
		locked := false
		peerKeys := make([]string, 0, len(chats))
		var canonical *kb.Chat
		for _, c := range chats {
			if c == nil || c.Kind == "bot" {
				return dreamStyleEntityRef{}, false
			}
			if c.Kind == "group" {
				hasGroup = true
			} else {
				hasNonGroup = true
			}
			if kbwire.TaggingFieldLocked(&c.Tagging, "communication_style") {
				locked = true
			}
			peerKeys = append(peerKeys, kb.KindChat+":"+c.ID)
			if canonical == nil && strings.TrimSpace(c.CommunicationStyle) != "" {
				canonical = c
			}
		}
		if hasGroup && hasNonGroup {
			return dreamStyleEntityRef{}, false
		}
		if canonical == nil {
			canonical = chats[0]
		}
		label := strings.TrimSpace(canonical.Name)
		if label == "" {
			label = canonical.ID
		}
		return dreamStyleEntityRef{
			Kind:         assistantwire.MemoryDreamStyleChat,
			ID:           canonical.ID,
			Key:          kb.KindChat + ":" + canonical.ID,
			Label:        label,
			CurrentStyle: kb.SanitizeCommunicationStyle(canonical.CommunicationStyle),
			Locked:       locked,
			PeerKeys:     peerKeys,
		}, true
	}

	if !allowPersonFallback {
		return dreamStyleEntityRef{}, false
	}
	people, okPeople := ownerstyle.ResolveDirectPeople(e, target, nil)
	if !okPeople || len(people) == 0 {
		return dreamStyleEntityRef{}, false
	}
	allPeople, okSib := expandDreamStylePeopleSiblingsStrict(e, people)
	if !okSib || len(allPeople) == 0 {
		return dreamStyleEntityRef{}, false
	}
	locked := false
	peerKeys := make([]string, 0, len(allPeople))
	var canonical *kb.Person
	for _, p := range allPeople {
		if p == nil || p.Status == "ignored" || p.Status == "self" {
			return dreamStyleEntityRef{}, false
		}
		if kbwire.TaggingFieldLocked(&p.Tagging, "communication_style") {
			locked = true
		}
		peerKeys = append(peerKeys, kb.KindPerson+":"+p.ID)
		if canonical == nil && strings.TrimSpace(p.CommunicationStyle) != "" {
			canonical = p
		}
	}
	if canonical == nil {
		canonical = allPeople[0]
	}
	label := strings.TrimSpace(canonical.Name)
	if label == "" {
		label = canonical.ID
	}
	return dreamStyleEntityRef{
		Kind:         assistantwire.MemoryDreamStylePerson,
		ID:           canonical.ID,
		Key:          kb.KindPerson + ":" + canonical.ID,
		Label:        label,
		CurrentStyle: kb.SanitizeCommunicationStyle(canonical.CommunicationStyle),
		Locked:       locked,
		PeerKeys:     peerKeys,
	}, true
}

func expandDreamStylePeopleSiblingsStrict(e *kb.Engine, people []*kb.Person) ([]*kb.Person, bool) {
	seen := map[string]bool{}
	var out []*kb.Person
	for _, p := range people {
		sibs, ok := ownerstyle.PersonSiblingsStrict(e, p)
		if !ok {
			return nil, false
		}
		for _, sp := range sibs {
			if sp == nil || seen[sp.ID] {
				continue
			}
			if sp.Status == "ignored" || sp.Status == "self" {
				return nil, false
			}
			seen[sp.ID] = true
			out = append(out, sp)
		}
	}
	if len(out) > 1 && !ownerstyle.DirectPeopleConsistent(out) {
		return nil, false
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, true
}

// verifyDreamStyleEntity re-reads the target entity strictly and enforces every Wave E-2
// visibility, quarantine, bot, sensitivity, and lock guard fail-closed.
func (s *Component) verifyDreamStyleEntity(
	ctx context.Context,
	e *kb.Engine,
	cand *dreamStyleCandidate,
	visCfg *assistantwire.InboxVisibilityConfig,
) (dreamStyleEntityRef, bool) {
	if e == nil || e.Store == nil || cand == nil {
		return dreamStyleEntityRef{}, false
	}
	ref, ok := resolveDreamStyleEntity(e, cand.SeedSource, cand.SeedConv, cand.SeedContact, cand.AllowPerson)
	if !ok {
		return dreamStyleEntityRef{}, false
	}
	target := ownerstyle.Target{Source: cand.SeedSource, Conversation: cand.SeedConv}
	if ref.Kind == assistantwire.MemoryDreamStyleChat {
		chats, okChats := ownerstyle.ResolveChats(e, target)
		if !okChats || len(chats) == 0 {
			return dreamStyleEntityRef{}, false
		}
		allGroup := true
		for _, c := range chats {
			if c == nil || c.Kind == "bot" {
				return dreamStyleEntityRef{}, false
			}
			if c.Kind != "group" {
				allGroup = false
			}
			if ownerstyle.EntitySensitive(e, c.Tagging, c.Projects) ||
				ownerstyle.ChatDirectPersonSensitive(e, c) ||
				s.host.OwnerStyle().ChatDirectPeopleExcluded(ctx, e, c, visCfg) {
				return dreamStyleEntityRef{}, false
			}
		}
		target.KbChat = ref.ID
		target.IsDirect = !allGroup
		targetIDs := ownerstyle.TargetIDs(target, chats)
		for alias := range cand.ExtraAliases {
			targetIDs[alias] = true
		}
		if !allGroup {
			// Include direct chat member SourceIDs (and siblings) so ownerStyleHasBotInboxItem
			// catches KindBot inbox items even when FeedID differs from SenderID.
			for _, c := range chats {
				if c == nil || c.Kind == "group" {
					continue
				}
				for _, pid := range c.People {
					p, exists, pErr := e.Store.PersonStrict(pid)
					if pErr != nil {
						return dreamStyleEntityRef{}, false
					}
					if !exists || p == nil || p.Status == "self" {
						continue
					}
					if sid := strings.TrimSpace(p.SourceID); sid != "" {
						targetIDs[sid] = true
					}
					sibs, okSib := ownerstyle.PersonSiblingsStrict(e, p)
					if !okSib {
						return dreamStyleEntityRef{}, false
					}
					for _, sp := range sibs {
						if sp != nil && sp.Status != "self" {
							if sid := strings.TrimSpace(sp.SourceID); sid != "" {
								targetIDs[sid] = true
							}
						}
					}
				}
			}
		}
		if s.host.OwnerStyle().VisibilityExcluded(ctx, target, chats, targetIDs, visCfg) {
			return dreamStyleEntityRef{}, false
		}
		if s.host.HasBotInboxItem(ctx, target, chats, targetIDs) {
			return dreamStyleEntityRef{}, false
		}
		return ref, true
	}

	// KindPerson path: strictly unambiguous direct/mail contact with no existing kb.Chat.
	target.IsDirect = true
	target.ContactID = cand.SeedContact
	if target.ContactID == "" {
		target.ContactID = cand.SeedConv
	}
	people, okPeople := ownerstyle.ResolveDirectPeople(e, target, nil)
	if !okPeople || len(people) == 0 {
		return dreamStyleEntityRef{}, false
	}
	allPeople, okSib := expandDreamStylePeopleSiblingsStrict(e, people)
	if !okSib || len(allPeople) == 0 {
		return dreamStyleEntityRef{}, false
	}
	targetIDs := ownerstyle.TargetIDs(target, nil)
	for alias := range cand.ExtraAliases {
		targetIDs[alias] = true
	}
	for _, p := range allPeople {
		if p.SourceID != "" {
			targetIDs[p.SourceID] = true
		}
		if ownerstyle.EntitySensitive(e, p.Tagging, p.Projects) || s.host.OwnerStyle().PersonDMExcluded(ctx, e, p, visCfg) {
			return dreamStyleEntityRef{}, false
		}
		for _, cid := range p.Chats {
			c, exists, chatErr := e.Store.ChatStrict(cid)
			if chatErr != nil {
				return dreamStyleEntityRef{}, false
			}
			if exists && c != nil && c.Kind == "bot" {
				return dreamStyleEntityRef{}, false
			}
		}
	}
	if s.host.OwnerStyle().VisibilityExcluded(ctx, target, nil, targetIDs, visCfg) {
		return dreamStyleEntityRef{}, false
	}
	if s.host.HasBotInboxItem(ctx, target, nil, targetIDs) {
		return dreamStyleEntityRef{}, false
	}
	return ref, true
}

func (c *Component) verifyDreamStyleProposalRecord(ctx context.Context, e *kb.Engine, rec assistantwire.MemoryDreamProposalRecord, vis *assistantwire.InboxVisibilityConfig) (dreamStyleEntityRef, bool) {
	aliases := make(map[string]bool, len(rec.ExtraAliases))
	for _, a := range rec.ExtraAliases {
		aliases[a] = true
	}
	cand := &dreamStyleCandidate{
		SeedSource: rec.SeedSource, SeedConv: rec.SeedConv, SeedContact: rec.SeedContact,
		AllowPerson: rec.AllowPerson, ExtraAliases: aliases,
	}
	return c.verifyDreamStyleEntity(ctx, e, cand, vis)
}

func (c *Component) listMemoryDreamProposals(ctx context.Context) (assistantwire.MemoryDreamProposalsResponse, error) {
	st := c.host.Store()
	if st == nil || c.host.Hello(ctx).Assistant.Standby {
		return assistantwire.MemoryDreamProposalsResponse{}, ErrUnavailable
	}
	inboxCfg, err := c.host.InboxConfigFresh(ctx)
	if err != nil {
		return assistantwire.MemoryDreamProposalsResponse{}, ErrUnavailable
	}
	recs, err := ProposalsAt(st).ListPending(ctx)
	if err != nil {
		return assistantwire.MemoryDreamProposalsResponse{}, err
	}
	regCount, err := RegressionPoolAt(st).Count(ctx)
	if err != nil {
		return assistantwire.MemoryDreamProposalsResponse{}, err
	}
	regressionOn := regressionGateEnabled()
	if regressionOn {
		ctx = withRegressionGateEnvironment(ctx)
	}
	e, kbErr := c.host.Knowledge().Get(ctx)
	proposals := make([]assistantwire.MemoryDreamProposal, 0, len(recs))
	for _, r := range recs {
		if r.Scope == assistantwire.MemoryDreamProposalScopeEntityStyle {
			if kbErr != nil || e == nil || e.Store == nil {
				continue
			}
			verified, allowed := c.verifyDreamStyleProposalRecord(ctx, e, r, inboxCfg.Visibility)
			if !allowed || verified.Key != r.EntityKey || verified.Locked {
				continue
			}
		}
		prop := r.MemoryDreamProposal
		if prop.Pairs == nil {
			prop.Pairs = []assistantwire.MemoryDreamFewShotPair{}
		}
		if regressionOn && r.Scope == assistantwire.MemoryDreamProposalScopeEntityStyle {
			summary, summaryErr := regressionGateSummary(ctx, st, r)
			if summaryErr != nil {
				return assistantwire.MemoryDreamProposalsResponse{}, summaryErr
			}
			prop.Regression = &summary
		}
		proposals = append(proposals, prop)
	}
	// Run all KB/visibility checks outside the conversation write guard's read side; hold it only for the final tombstone check.
	devices := c.host.DeviceList(ctx)
	vctx, vcancel := context.WithTimeout(ctx, 2*time.Second)
	refs := FilterProposalSourcesOnly(proposals, c.host.ManagerID(), func(machine, id string) bool {
		return validSessionID(id) && c.host.ConversationIDAvailable(vctx, id) == nil &&
			c.host.ConversationAvailable(vctx, machine, id) == nil && !c.host.ShadowedAssistant(vctx, machine, id) &&
			!c.host.JustMeNow(machine, id) && !c.host.OriginBlocked(vctx, machine, id, inboxCfg.Visibility, devices)
	})
	vcancel()

	release := c.host.HoldDeletes()
	tctx, tcancel := context.WithTimeout(ctx, 2*time.Second)
	proposals, err = DropDeletedProposals(proposals, refs, func(id string) (bool, error) {
		cerr := c.host.ConversationIDAvailable(tctx, id)
		if durablehistory.IsConversationDeleted(cerr) {
			return true, nil
		}
		return false, cerr
	})
	tcancel()
	release()
	if err != nil {
		return assistantwire.MemoryDreamProposalsResponse{}, err
	}
	response := assistantwire.MemoryDreamProposalsResponse{Proposals: proposals, RegressionCount: regCount}
	if preferenceEvidenceEnabled() {
		summary, summaryErr := preferenceEvidenceSummary(ctx, st)
		if summaryErr != nil {
			return assistantwire.MemoryDreamProposalsResponse{}, summaryErr
		}
		response.PreferenceEvidence = &summary
	}
	return response, nil
}

func (c *Component) approveMemoryDreamProposal(ctx context.Context, id assistantwire.MemoryDreamProposalID) (assistantwire.MemoryDreamProposalDecisionResponse, error) {
	st := c.host.Store()
	if st == nil || c.host.Hello(ctx).Assistant.Standby {
		return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrUnavailable
	}
	now := time.Now().UTC()
	runID := NewOperationID(now, randomHex(12))
	releaseInFlight := c.trackInFlightRun(runID)
	defer releaseInFlight()
	ps := ProposalsAt(st)
	rec, err := ps.ClaimApplying(ctx, id, runID)
	if err != nil {
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	release := func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = ps.ReleaseApplying(rctx, id, runID)
	}

	beginRun := func(c context.Context, opID assistantwire.MemoryDreamOperationID) (Run, error) {
		return At(st).BeginWithID(c, dreamStyle, opID, now)
	}
	if rec.Scope == assistantwire.MemoryDreamProposalScopeGlobalBoundary {
		if !c.host.KBWriteAllowed(ctx, rec.After, "") {
			release()
			return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrProposalConflict
		}
		return ApproveGlobalBoundary(ctx, st, rec, runID, now, beginRun, c.prepareMemoryDreamChange, c.finishMemoryDreamRun)
	}

	e, err := c.host.Knowledge().Get(ctx)
	if err != nil || e == nil || e.Store == nil || e.Store.ReadOnly() || !c.host.Knowledge().Writable(ctx) {
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrUnavailable
	}
	inboxCfg, err := c.host.InboxConfigFresh(ctx)
	if err != nil {
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	verified, allowed := c.verifyDreamStyleProposalRecord(ctx, e, rec, inboxCfg.Visibility)
	if !allowed || verified.Key != rec.EntityKey || verified.Locked || verified.CurrentStyle != rec.Before {
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrProposalConflict
	}
	rev, err := e.CommunicationStyleDreamRevision(string(verified.Kind), verified.ID, verified.CurrentStyle)
	if err != nil || (rec.StyleRevision != "" && rev != rec.StyleRevision) {
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrProposalConflict
	}
	cleanAfter := kb.SanitizeCommunicationStyle(rec.After)
	if cleanAfter == "" || cleanAfter != rec.After || cleanAfter == verified.CurrentStyle {
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrProposalConflict
	}
	if _, safe := ownerstyle.ProfileContentSafe(cleanAfter); !safe || !c.host.KBWriteAllowed(ctx, cleanAfter, "") {
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrProposalConflict
	}
	return ApproveEntityStyle(
		ctx, st, rec, runID, now, verified.Kind, verified.ID, verified.CurrentStyle, cleanAfter, rev,
		beginRun, c.prepareMemoryDreamChange,
		func(_ context.Context, opID assistantwire.MemoryDreamOperationID, change Change) (bool, error) {
			state, err := e.ApplyCommunicationStyleDream(string(verified.Kind), verified.ID, string(opID), rev, change.Before, change.After)
			return state == kb.CommunicationStyleDreamApplied, err
		},
		c.finishMemoryDreamRun,
	)
}

func (c *Component) rejectMemoryDreamProposal(ctx context.Context, id assistantwire.MemoryDreamProposalID) (assistantwire.MemoryDreamProposalDecisionResponse, error) {
	st := c.host.Store()
	if st == nil || c.host.Hello(ctx).Assistant.Standby {
		return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrUnavailable
	}
	return RejectProposal(ctx, st, memoryDreamStyleKey, id, time.Now().UTC())
}
