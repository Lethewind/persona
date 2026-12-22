package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
)

// memoryMainEntityMax caps the non-sensitive local memory attached automatically to a main-chat turn when the
// current user message mentions high-discriminability entities (projects, repos, people, machines, tools/services).
const (
	memoryMainEntityMax        = 1536
	memoryMainKBStyleMaxCount  = 2
	memoryMainKBStyleTimeLimit = 100 * time.Millisecond
)

// The entity subject stopwords, high-discriminability matching, whole-word boundaries
// and the matched-candidate ranking/selection core live in the pure memrecall package
// (memrecall/entity.go) with their table-driven tests; this root file keeps the Service
// wiring: authorization, sensitivity/scene filtering, the byte budget and rendering.

// nonSensitiveExtensionEntries returns the entries from b that conversation session may use and that carry no
// sensitive category (strictly non-sensitive and known).
func (s *Service) nonSensitiveExtensionEntries(ctx context.Context, session string, b memoryExtensionBatch, f assembleFor) []memoryExtensionEntry {
	return memoryapp.SelectEntities(b.Entries, memoryAssembly(f), s.memoryExtensionUses(ctx, b.Tagged), memoryUsage)
}

func normalizeMemoryLine(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(oneLine(prompts.ContextBody(text))), " "))
}

// standingTurnDedup returns a TurnDedup seeded with the standing entries for session,
// used when entity or leader project sections are invoked outside a Context() pass.
func (s *Service) standingTurnDedup(ctx context.Context, machine, session string, b memoryExtensionBatch) *memrecall.TurnDedup {
	d := memrecall.NewTurnDedup()
	b.Entries = s.live.standing.Open(machine, session, "").Select(b.Entries)
	if len(b.Entries) == 0 {
		return d
	}
	f := s.assembleForConversation(ctx, session, memoryapp.RoleStanding)
	f.renderStanding = true
	a := s.assembleExtension(ctx, f, b)
	_, selected := memoryapp.Standing(a.Entries, f.MemoryLang, b.standingBudget(s.memoryExtensionStandingBytes(ctx)))
	for _, e := range selected {
		d.Add(string(e.ID), normalizeMemoryLine(e.Text))
	}
	return d
}

// memoryEntityNonMainOn reports the owner switch assistant.memory_entity_non_main. An unset or unreadable
// setting is off, so the default keeps the historical main-conversation-only entity section.
func (s *Service) memoryEntityNonMainOn(ctx context.Context) bool {
	v, ok := s.settingsLastGood(ctx)
	return ok && v.MemoryEntityNonMain != nil && *v.MemoryEntityNonMain
}

func (s *Service) entityMemorySection(ctx context.Context, machine, session, query string) string {
	return s.entityMemorySectionWith(ctx, machine, session, query, nil)
}

func (s *Service) entityMemorySectionWith(ctx context.Context, machine, session, query string, dedup *memrecall.TurnDedup) string {
	if strings.TrimSpace(query) == "" {
		return ""
	}
	if !s.canReadPersonalMemory(ctx, machine, session) {
		return ""
	}
	f := s.assembleForConversation(ctx, session, memoryapp.RoleRecall)
	f.Scene = f.Scene.WithQuery(query)
	limit := memoryMainEntityMax
	if f.Scene.InSpace() {
		limit = 2560
	} else if !memrecall.EntityRecallOpen(s.memoryEntityNonMainOn(ctx), s.isMain(ctx, session)) {
		return ""
	}
	b := s.cachedExtensionMemoryBatch(ctx)
	if dedup == nil {
		dedup = s.standingTurnDedup(ctx, machine, session, b)
	}
	if f.Scene.InSpace() {
		b = s.sceneBatch(ctx, f.Scene, true, b)
	}
	visible := s.nonSensitiveExtensionEntries(ctx, session, b, f)
	section, delivered := f.Scene.Dynamic(visible, f.MemoryLang, limit, dedup, normalizeMemoryLine, func(e memoryExtensionEntry) string {
		if !f.MemoryCheck {
			return ""
		}
		return e.Provenance(f.MemoryPlace, f.MemoryMain, f.MemoryLang)
	}, func() []string {
		return s.mainKBEntityStyleLines(ctx, machine, session, strings.ToLower(query), f.MemoryLang)
	})
	s.journalMemory(ctx, session, "", "entity", delivered)
	return section
}

// mainKBEntityStyleLines returns up to memoryMainKBStyleMaxCount compact communication_style lines
// for non-sensitive, visibility-allowed KB contacts/chats explicitly named in queryLower.
func (s *Service) mainKBEntityStyleLines(ctx context.Context, machine, session, queryLower, lang string) []string {
	if s == nil || ctx.Err() != nil {
		return nil
	}
	if s.justMeNow(machine, session) || s.sessionSpacePolicyBlocked(ctx, machine, session) || s.outwardReader(ctx, machine, session) {
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, memoryMainKBStyleTimeLimit)
	defer cancel()

	e, err := s.knowledge.Get(lookupCtx)
	if err != nil || e == nil || e.Store == nil {
		return nil
	}
	cfg, cfgErr := s.inboxConfigFresh(lookupCtx)
	if cfgErr != nil {
		// Authorization boundary: unknown visibility policy must fail closed.
		return nil
	}
	visCfg := cfg.Visibility
	deadline, hasDeadline := lookupCtx.Deadline()
	if !hasDeadline {
		deadline = time.Now().Add(memoryMainKBStyleTimeLimit)
	}
	peopleDeadline := deadline
	if rem := time.Until(deadline); rem > 0 {
		peopleDeadline = time.Now().Add(rem / 2)
	}

	type styleHit struct {
		kind       string
		id         string
		name       string
		style      string
		longestHit int
		relevance  int
	}
	var hits []styleHit

	for _, p := range e.Store.PeopleWithCommunicationStyle(peopleDeadline) {
		if lookupCtx.Err() != nil || time.Now().After(peopleDeadline) {
			break
		}
		if p == nil || p.Status == "ignored" || p.Status == "self" {
			continue
		}
		hitLen, ok := memrecall.MatchEntityInQuery(queryLower, p.Name)
		if !ok {
			continue
		}
		siblings, okSib := ownerstyle.PersonSiblingsStrict(e, p)
		if !okSib {
			continue
		}
		sensitive := false
		for _, sp := range siblings {
			if ownerstyle.EntitySensitive(e, sp.Tagging, sp.Projects) {
				sensitive = true
				break
			}
			for _, cid := range sp.Chats {
				c, exists, chatErr := e.Store.ChatStrict(cid)
				if chatErr != nil || (exists && c != nil && ownerstyle.EntitySensitive(e, c.Tagging, c.Projects)) {
					sensitive = true
					break
				}
			}
			if sensitive {
				break
			}
		}
		if sensitive {
			continue
		}
		style, safe := ownerstyle.ProfileContentSafe(p.CommunicationStyle)
		if !safe {
			continue
		}
		// Enforce visibility/privacy boundaries for the contact, sibling records, and linked chats.
		personTarget := ownerstyle.Target{Source: ownerstyle.PersonConnector(p), Conversation: p.SourceID, ContactID: p.SourceID, IsDirect: true}
		if s.ownerstyle().VisibilityExcluded(lookupCtx, personTarget, nil, ownerstyle.TargetIDs(personTarget, nil), visCfg) {
			continue
		}
		if s.ownerstyle().PersonDMExcluded(lookupCtx, e, p, visCfg) {
			continue
		}
		hits = append(hits, styleHit{
			kind:       kb.KindPerson,
			id:         p.ID,
			name:       p.Name,
			style:      style,
			longestHit: hitLen,
			relevance:  p.Relevance,
		})
	}

	for _, c := range e.Store.ChatsWithCommunicationStyle(deadline) {
		if lookupCtx.Err() != nil || time.Now().After(deadline) {
			break
		}
		if c == nil || c.Ended() {
			continue
		}
		hitLen, ok := memrecall.MatchEntityInQuery(queryLower, c.Name)
		if !ok {
			continue
		}
		if ownerstyle.EntitySensitive(e, c.Tagging, c.Projects) || ownerstyle.ChatDirectPersonSensitive(e, c) {
			continue
		}
		style, safe := ownerstyle.ProfileContentSafe(c.CommunicationStyle)
		if !safe {
			continue
		}
		ct := ownerstyle.Target{Source: knowledge.ChatConnector(c), Conversation: c.SourceID, KbChat: c.ID, IsDirect: c.Kind != "group"}
		chats, okChats := ownerstyle.ResolveChats(e, ct)
		if !okChats {
			continue
		}
		if len(chats) == 0 {
			chats = []*kb.Chat{c}
		}
		peerBlocked := false
		for _, pc := range chats {
			if ownerstyle.EntitySensitive(e, pc.Tagging, pc.Projects) ||
				ownerstyle.ChatDirectPersonSensitive(e, pc) ||
				s.ownerstyle().ChatDirectPeopleExcluded(lookupCtx, e, pc, visCfg) {
				peerBlocked = true
				break
			}
		}
		if peerBlocked {
			continue
		}
		if s.ownerstyle().VisibilityExcluded(lookupCtx, ct, chats, ownerstyle.TargetIDs(ct, chats), visCfg) {
			continue
		}
		hits = append(hits, styleHit{
			kind:       kb.KindChat,
			id:         c.ID,
			name:       c.Name,
			style:      style,
			longestHit: hitLen,
			relevance:  c.Relevance,
		})
	}

	if len(hits) == 0 {
		return nil
	}
	slices.SortStableFunc(hits, func(x, y styleHit) int {
		if c := cmp.Compare(y.longestHit, x.longestHit); c != 0 {
			return c
		}
		if c := cmp.Compare(y.relevance, x.relevance); c != 0 {
			return c
		}
		if c := cmp.Compare(x.kind, y.kind); c != 0 {
			return c
		}
		return cmp.Compare(x.id, y.id)
	})
	if len(hits) > memoryMainKBStyleMaxCount {
		hits = hits[:memoryMainKBStyleMaxCount]
	}
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		if line := prompts.FormatEntityCommunicationStyle(lang, h.name, h.style); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func appendSnapshotSection(snapshot, section string) string {
	if section == "" {
		return snapshot
	}
	if snapshot != "" && !strings.HasSuffix(snapshot, "\n") {
		snapshot += "\n"
	}
	return snapshot + section + "\n"
}
