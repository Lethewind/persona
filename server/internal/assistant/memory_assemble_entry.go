package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Ledger-entry classification for the assembler (#13532, docs/assistant/health.md "Memory by scene"): the one place reading an entry's source space and categories.

// memoryEntrySource lists ledger entries newest first (each page the next older one): the manager database, or a test's.
type memoryEntrySource interface {
	NewestAssistantEntries(context.Context, proto.AssistantEntriesParams, bool) (proto.AssistantEntriesResult, error)
}

// memoryEntrySrc is where the assembler reads entries: Service.memoryEntries when a test set one, else the manager database; nil when there is none.
func (s *Service) memoryEntrySrc() memoryEntrySource {
	if s.memoryEntries != nil {
		return s.memoryEntries
	}
	st, _ := s.store().(memoryEntrySource)
	return st
}

// entryTrackUnknown marks an entry whose track cannot be told: it is in no conversation's own track and not known.
const entryTrackUnknown = memoryapp.UnknownTrack

// memoryEntryUses computes source track, own/track-default categories and untagged conversation tags; unknown category or track makes an entry not known (info_use.go holds the scene rules).
func (s *Service) memoryEntryUses(ctx context.Context, entries []proto.AssistantEntry) func(proto.AssistantEntry) infoUse {
	tagging := s.infoTagging(ctx)
	type floor struct {
		cats []string
		ok   bool
	}
	floors := map[string]floor{}
	floorOf := func(space string) floor {
		if f, ok := floors[space]; ok {
			return f
		}
		cats, ok := s.trackFloor(ctx, space)
		floors[space] = floor{cats, ok}
		return floors[space]
	}
	var sessions, untagged []string
	seen, seenUntagged := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		sid := e.Source.Session
		if sid == "" {
			continue
		}
		if !seen[sid] {
			seen[sid] = true
			sessions = append(sessions, sid)
		}
		if len(e.Category) == 0 && !seenUntagged[sid] {
			seenUntagged[sid] = true
			untagged = append(untagged, sid)
		}
	}
	var spaces map[string]spaceTold
	if len(sessions) > 0 {
		spaces = s.conversationSpaces(ctx, sessions)
	}
	var rows map[string][]db.InfoCategory
	readOK := true
	if st, durable := s.store().(infoCategoryStore); durable && len(untagged) > 0 {
		rctx, cancel := context.WithTimeout(ctx, infoCategoryStoreTimeout)
		var err error
		rows, err = st.InfoCategories(rctx, db.InfoCategoryConversation, untagged)
		cancel()
		if err != nil {
			s.logf("memory: entry categories: %v", err)
			readOK = false
		}
	}
	return func(e proto.AssistantEntry) infoUse {
		sid := e.Source.Session
		track, trackKnown := e.OriginSpace, true
		if sid != "" {
			told := spaces[sid]
			switch {
			case told.known && told.space != track:
				track, trackKnown = told.space, track == ""
			case !told.known && track == "":
				track, trackKnown = entryTrackUnknown, false
			}
		}
		cats, ok := normalCategories(e.Category)
		f := floorOf(track)
		known := ok && f.ok && trackKnown
		if len(cats) == 0 {
			tagged := false
			for _, r := range rows[sid] {
				tagged = true
				if !r.RemovedByUser {
					cats = append(cats, r.Category)
				}
			}
			if tagging {
				known = known && readOK && tagged && !s.infoTagWaiting.Has(sid)
			} else {
				known = known && (sid == "" || readOK)
			}
		}
		cats, _ = normalCategories(append(cats, f.cats...))
		return infoUse{Categories: cats, Known: known, SourceTrack: track}
	}
}

// The memory extension is the assembler's second source (#13586): memory.entries supplies origin_space, categories, standing/rank and the optional applicability triple; memoryExtensionUses applies the same scene rules as the ledger.

// memoryExtensionIDPrefix starts the id of every entry of the memory extension as the assembler carries it, so a to-do's brief tells them from the ledger's.
const memoryExtensionIDPrefix = memoryapp.ExtensionEntryIDPrefix

// memoryExtensionEntry is an entry of the memory extension as a source hands it over.
type memoryExtensionEntry = memoryapp.Entry

// memoryExtensionBatch joins validated rows with per-source cache diagnostics.
type memoryExtensionBatch struct {
	Entries       []memoryExtensionEntry
	Tagged        bool
	Names         []string
	StandingBytes int
	Drops         map[string]int
}

// standingBudget applies the pure memoryapp budget rule with this manager's choices (#15312).
func (b memoryExtensionBatch) standingBudget(owner int) int {
	return min(memoryapp.StandingCeiling, memoryapp.StandingBudget(b.StandingBytes, owner, memoryapp.StandingDefault,
		memoryapp.StandingCeiling, memoryExtensionStandingOptions))
}

// memoryExtensionSource hands the assembler the memory extension's entries: personal says the receiver may see what is about the owner (every one of them is).
type memoryExtensionSource interface {
	MemoryExtensionEntries(ctx context.Context, personal bool) (memoryExtensionBatch, error)
}

// memoryExtensionEntries is the batch for an assembly: none without a source or when personal entries may not be seen.
func (s *Service) memoryExtensionEntries(ctx context.Context, personal bool) memoryExtensionBatch {
	if s.memoryExtension == nil || !personal {
		return memoryExtensionBatch{}
	}
	b, err := s.memoryExtension.MemoryExtensionEntries(ctx, personal)
	if err != nil {
		s.logf("memory: extension entries: %v", err)
		return memoryExtensionBatch{}
	}
	return b
}

// memoryExtensionUses applies the same strict rules: tagged entries keep their track and inherit defaults; untagged ones are unknown-track and sensitive elsewhere; unknown category/track is not known.
func (s *Service) memoryExtensionUses(ctx context.Context, tagged bool) func(proto.AssistantEntry) infoUse {
	return func(e proto.AssistantEntry) infoUse {
		cats, ok := normalCategories(e.Category)
		if !tagged {
			return infoUse{Categories: cats, SourceTrack: entryTrackUnknown}
		}
		floor, floorOK := s.trackFloor(ctx, e.OriginSpace)
		cats, _ = normalCategories(append(cats, floor...))
		return infoUse{Categories: cats, Known: ok && floorOK, SourceTrack: e.OriginSpace}
	}
}

// memorySources are the assembler's sources together, oldest first: the memory extension's entries, then the ledger's. Each entry is seen by its own source's rules and spends its own source's budget (assembleEntries).
func (s *Service) memorySources(ctx context.Context, ledger []proto.AssistantEntry, ext memoryExtensionBatch, f assembleFor) ([]proto.AssistantEntry, func(proto.AssistantEntry) infoUse) {
	return memoryapp.Sources(ledger, ext.Entries, f.Scene, f.MemoryLang, s.memoryEntryUses(ctx, ledger), s.memoryExtensionUses(ctx, ext.Tagged))
}
