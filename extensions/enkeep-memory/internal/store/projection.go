package store

import (
	"maps"
	"slices"
	"strings"
	"time"
	"unique"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
)

func internStr(s string) string {
	if s == "" {
		return ""
	}
	return unique.Make(s).Value()
}

// stringPool is a short-lived, load-time-only string deduplication map
// discarded as soon as decoding or InternStrings finishes. It deduplicates
// repeated ColdClaimMember and member-ID strings without adding permanent
// weak-pointer/hash-trie metadata to Go's global unique table.
type stringPool map[string]string

func (p stringPool) intern(s string) string {
	if s == "" {
		return ""
	}
	if existing, ok := p[s]; ok {
		return existing
	}
	p[s] = s
	return s
}

// compactSlice shrinks oversized slice backing arrays left by json.Decoder 2x growth and clips capacity to length.
// For omitempty slices, empty slices collapse to nil so no backing memory is retained.
func compactSlice[S ~[]E, E any](s S) S {
	if len(s) == 0 {
		return nil
	}
	if cap(s) > len(s) {
		cp := make(S, len(s))
		copy(cp, s)
		return slices.Clip(cp)
	}
	return slices.Clip(s)
}

// compactNonNilSlice shrinks oversized slice backing arrays while preserving nil vs non-nil empty semantics.
func compactNonNilSlice[S ~[]E, E any](s S) S {
	if s == nil {
		return nil
	}
	if len(s) == 0 {
		return make(S, 0)
	}
	if cap(s) > len(s) {
		cp := make(S, len(s))
		copy(cp, s)
		return slices.Clip(cp)
	}
	return slices.Clip(s)
}

func internStoreEvidence(ev []Evidence) []Evidence {
	ev = compactNonNilSlice(ev)
	for i := range ev {
		e := &ev[i]
		e.Chat = internStr(e.Chat)
		e.Day = internStr(e.Day)
		e.Speaker = internStr(e.Speaker)
		e.Role = internStr(e.Role)
	}
	return ev
}

func internItem(it *Item) {
	if it == nil {
		return
	}
	it.Class = internStr(it.Class)
	it.Scope = internStr(it.Scope)
	it.Kind = internStr(it.Kind)
	it.Confidence = internStr(it.Confidence)
	it.Status = internStr(it.Status)
	it.FirstSeen = internStr(it.FirstSeen)
	it.LastSeen = internStr(it.LastSeen)
	it.Prompt = internStr(it.Prompt)
	it.Ruleset = internStr(it.Ruleset)
	it.Updated = internStr(it.Updated)
	it.Evidence = internStoreEvidence(it.Evidence)
	it.Flags = compactSlice(it.Flags)
	for i := range it.Flags {
		it.Flags[i] = internStr(it.Flags[i])
	}
	it.Days = compactNonNilSlice(it.Days)
	for i := range it.Days {
		it.Days[i] = internStr(it.Days[i])
	}
	it.Weeks = compactNonNilSlice(it.Weeks)
	for i := range it.Weeks {
		it.Weeks[i] = internStr(it.Weeks[i])
	}
}

// InternStrings deduplicates high-repetition read-only strings across s using Go unique.Make and compacts
// oversized slice capacities left by json.Decoder so resident heap stays tight without altering any values.
func (s *State) InternStrings() {
	if s == nil {
		return
	}
	s.ActiveDays = compactSlice(s.ActiveDays)
	for i := range s.ActiveDays {
		s.ActiveDays[i] = internStr(s.ActiveDays[i])
	}
	s.Reruns = compactSlice(s.Reruns)
	s.RerunQueue = compactSlice(s.RerunQueue)
	s.ForceReruns = compactSlice(s.ForceReruns)
	s.Tombstones = compactSlice(s.Tombstones)
	for i := range s.Tombstones {
		s.Tombstones[i].Facet = entry.Facet(internStr(string(s.Tombstones[i].Facet)))
	}
	s.Rejections = compactNonNilSlice(s.Rejections)
	for i := range s.Rejections {
		s.Rejections[i].Class = internStr(s.Rejections[i].Class)
		s.Rejections[i].Code = internStr(s.Rejections[i].Code)
		s.Rejections[i].Day = internStr(s.Rejections[i].Day)
	}
	s.Digs = compactSlice(s.Digs)
	for i := range s.Digs {
		s.Digs[i].Day = internStr(s.Digs[i].Day)
		s.Digs[i].Decision = internStr(s.Digs[i].Decision)
		s.Digs[i].Ref = internStr(s.Digs[i].Ref)
	}
	s.Proposals = compactNonNilSlice(s.Proposals)
	for _, p := range s.Proposals {
		if p == nil {
			continue
		}
		p.Kind = internStr(p.Kind)
		p.Risk = internStr(p.Risk)
		p.Status = internStr(p.Status)
		p.Verdict = internStr(p.Verdict)
		p.Created = internStr(p.Created)
		p.Shown = internStr(p.Shown)
		p.Decided = internStr(p.Decided)
		p.Needs = internStr(p.Needs)
		p.Items = compactSlice(p.Items)
		p.Evidence = internStoreEvidence(p.Evidence)
	}
	s.Applied = compactNonNilSlice(s.Applied)
	for _, ap := range s.Applied {
		if ap == nil {
			continue
		}
		ap.Run = internStr(ap.Run)
		ap.Kind = internStr(ap.Kind)
		ap.Entity = internStr(ap.Entity)
		ap.Before = compactNonNilSlice(ap.Before)
		ap.After = compactNonNilSlice(ap.After)
		ap.Update = compactNonNilSlice(ap.Update)
		ap.Free = compactSlice(ap.Free)
	}
	s.Runs = compactNonNilSlice(s.Runs)
	for _, r := range s.Runs {
		if r == nil {
			continue
		}
		r.Kind = internStr(r.Kind)
		r.Period = internStr(r.Period)
		r.Notes = compactSlice(r.Notes)
		r.Refusals = compactSlice(r.Refusals)
	}
	s.Usage = compactNonNilSlice(s.Usage)
	for _, u := range s.Usage {
		if u == nil {
			continue
		}
		u.Day = internStr(u.Day)
		u.Step = internStr(u.Step)
	}
	s.PersonMerges = compactSlice(s.PersonMerges)
	for i := range s.PersonMerges {
		s.PersonMerges[i].Persons = compactSlice(s.PersonMerges[i].Persons)
	}
	s.Corrections = compactSlice(s.Corrections)
	for i := range s.Corrections {
		s.Corrections[i].Verdicts = compactSlice(s.Corrections[i].Verdicts)
	}
	s.SpeakerChecks = compactSlice(s.SpeakerChecks)
	s.Readings = compactSlice(s.Readings)
	for day, refs := range s.Admitted {
		refs = compactSlice(refs)
		for i := range refs {
			refs[i] = internStr(refs[i])
		}
		s.Admitted[day] = refs
	}
	for k, r := range s.Rhythm {
		if r == nil {
			continue
		}
		r.TheirGaps = compactSlice(r.TheirGaps)
		r.UserGaps = compactSlice(r.UserGaps)
		s.Rhythm[k] = r
	}
	for f, defs := range s.Types {
		s.Types[f] = compactSlice(defs)
	}

	coldPool := make(stringPool, 1024)
	for _, e := range s.Entries {
		internEntryWithPool(e, coldPool)
	}

	for _, ct := range s.Contacts {
		if ct == nil {
			continue
		}
		ct.Person = internStr(ct.Person)
		ct.PortraitTier = internStr(ct.PortraitTier)
		ct.Manual = internStr(ct.Manual)
		ct.First = internStr(ct.First)
		ct.Last = internStr(ct.Last)
		ct.Aliases = compactSlice(ct.Aliases)
		for i := range ct.Aliases {
			ct.Aliases[i] = internStr(ct.Aliases[i])
		}
	}

	if g := s.Graph; g != nil {
		for _, n := range g.Nodes {
			if n == nil {
				continue
			}
			n.Type = internStr(n.Type)
			n.Status = internStr(n.Status)
			n.MergedInto = internStr(n.MergedInto)
			n.Created = internStr(n.Created)
			n.LastSeen = internStr(n.LastSeen)
			n.Refs = compactSlice(n.Refs)
			for i := range n.Refs {
				n.Refs[i] = internStr(n.Refs[i])
			}
			n.Aliases = compactSlice(n.Aliases)
			for i := range n.Aliases {
				n.Aliases[i].From = internStr(n.Aliases[i].From)
				if ev := n.Aliases[i].Evidence; ev != nil {
					ev.Chat = internStr(ev.Chat)
					ev.Day = internStr(ev.Day)
					ev.Speaker = internStr(ev.Speaker)
					ev.Role = internStr(ev.Role)
				}
			}
			for ak, av := range n.Attrs {
				n.Attrs[ak] = internStr(av)
			}
		}
		for _, a := range g.Assertions {
			if a == nil {
				continue
			}
			a.S = internStr(a.S)
			a.P = internStr(a.P)
			a.O = internStr(a.O)
			a.ValidFrom = internStr(a.ValidFrom)
			a.ValidTo = internStr(a.ValidTo)
			a.Observed = internStr(a.Observed)
			a.Status = internStr(a.Status)
			a.Confidence = internStr(a.Confidence)
			a.Source = internStr(a.Source)
			a.Prompt = internStr(a.Prompt)
			a.Ruleset = internStr(a.Ruleset)
			a.Evidence = internStoreEvidence(a.Evidence)
			a.Flags = compactSlice(a.Flags)
			for i := range a.Flags {
				a.Flags[i] = internStr(a.Flags[i])
			}
			for ak, av := range a.Attrs {
				a.Attrs[ak] = internStr(av)
			}
		}
		g.Merges = compactNonNilSlice(g.Merges)
	}

	for _, d := range s.Done {
		internDone(d)
	}
	for _, tg := range s.Triage {
		if tg == nil {
			continue
		}
		tg.Chat = internStr(tg.Chat)
		tg.Admit = internStr(tg.Admit)
		tg.Category = internStr(tg.Category)
	}
	for k, v := range s.Samples {
		s.Samples[k] = compactNonNilSlice(v)
	}
	for _, hr := range s.SessionHistory {
		if hr == nil {
			continue
		}
		hr.Gaps = compactSlice(hr.Gaps)
		for i := range hr.Gaps {
			hr.Gaps[i].Machine = internStr(hr.Gaps[i].Machine)
			hr.Gaps[i].Source = internStr(hr.Gaps[i].Source)
			hr.Gaps[i].Runtime = internStr(hr.Gaps[i].Runtime)
			hr.Gaps[i].Reason = internStr(hr.Gaps[i].Reason)
		}
	}
	for _, ss := range s.SeenSessions {
		if ss == nil {
			continue
		}
		ss.Agent = internStr(ss.Agent)
		ss.Project = internStr(ss.Project)
		ss.First = internStr(ss.First)
		ss.Last = internStr(ss.Last)
		ss.SessionClass = entry.SessionClass(internStr(string(ss.SessionClass)))
		ss.EmptyReason = internStr(ss.EmptyReason)
		ss.Cwd = internStr(ss.Cwd)
		ss.FirstMsgOrigin = internStr(ss.FirstMsgOrigin)
		ss.FirstMsgRelay = internStr(ss.FirstMsgRelay)
		ss.SessionClassReason = internStr(ss.SessionClassReason)
	}
	for _, j := range s.Judgements {
		if j == nil {
			continue
		}
		j.Dimension = internStr(j.Dimension)
		j.Confidence = internStr(j.Confidence)
		j.Chat = internStr(j.Chat)
		j.Day = internStr(j.Day)
		j.Pattern = internStr(j.Pattern)
		j.Counter = internStr(j.Counter)
		j.Filed = internStr(j.Filed)
		j.Prompt = internStr(j.Prompt)
		j.Ruleset = internStr(j.Ruleset)
		j.Evidence = internStoreEvidence(j.Evidence)
		j.Flags = compactSlice(j.Flags)
		for i := range j.Flags {
			j.Flags[i] = internStr(j.Flags[i])
		}
	}
	for _, r := range s.Rules {
		if r == nil {
			continue
		}
		r.Scope = internStr(r.Scope)
		r.Status = internStr(r.Status)
		r.FirstSeen = internStr(r.FirstSeen)
		r.LastSeen = internStr(r.LastSeen)
		r.Evidence = internStoreEvidence(r.Evidence)
		r.Days = compactNonNilSlice(r.Days)
		for i := range r.Days {
			r.Days[i] = internStr(r.Days[i])
		}
		r.Flags = compactSlice(r.Flags)
		for i := range r.Flags {
			r.Flags[i] = internStr(r.Flags[i])
		}
	}
	for _, p := range s.Patterns {
		if p == nil {
			continue
		}
		p.Dimension = internStr(p.Dimension)
		p.Status = internStr(p.Status)
		p.Trait = internStr(p.Trait)
		p.FirstSeen = internStr(p.FirstSeen)
		p.LastSeen = internStr(p.LastSeen)
		p.Members = compactSlice(p.Members)
		p.Days = compactSlice(p.Days)
		for i := range p.Days {
			p.Days[i] = internStr(p.Days[i])
		}
		p.Weeks = compactSlice(p.Weeks)
		for i := range p.Weeks {
			p.Weeks[i] = internStr(p.Weeks[i])
		}
		p.Chats = compactSlice(p.Chats)
		for i := range p.Chats {
			p.Chats[i] = internStr(p.Chats[i])
		}
		p.Counters = compactSlice(p.Counters)
		p.Prior = compactSlice(p.Prior)
		for i := range p.Prior {
			p.Prior[i].Chat = internStr(p.Prior[i].Chat)
			p.Prior[i].Day = internStr(p.Prior[i].Day)
			p.Prior[i].Speaker = internStr(p.Prior[i].Speaker)
			p.Prior[i].Role = internStr(p.Prior[i].Role)
		}
	}
	for _, tr := range s.Traits {
		if tr == nil {
			continue
		}
		tr.Status = internStr(tr.Status)
		tr.FirstSeen = internStr(tr.FirstSeen)
		tr.LastSeen = internStr(tr.LastSeen)
		tr.Patterns = compactSlice(tr.Patterns)
		tr.Open = compactSlice(tr.Open)
	}
	for _, d := range s.Digests {
		internDigest(d)
	}
	for _, it := range s.Items {
		internItem(it)
	}
}

// PublishedGen returns the current Copy-on-Write snapshot generation (0 before the first ReadProjection).
// Call with the store's lock held.
func (s *Store) PublishedGen() uint64 {
	if s == nil {
		return 0
	}
	return s.publishedGen
}

// ReadProjection advances the Copy-on-Write generation and builds a lightweight read-only State projection
// sharing immutable *entry.Entry pointers, Graph, Contacts, Proposals, and Items without JSON marshaling or
// duplicating cold historical domains. Call with the store's lock held.
func (s *Store) ReadProjection(now time.Time) *State {
	s.publishedGen++
	out := s.S.ReadProjection(now)
	out.readOnlyProjection = true
	if out.Graph != nil {
		out.Graph.SealSnapshot()
	}
	// When v3 Items live in items-v3.json sidecar, never pin transiently loaded Items into Live.snap.
	if s.HasItemsSidecar() {
		out.Items = map[string]*Item{}
	}
	return out
}

// MutateEntry returns a writable *entry.Entry for id under the Copy-on-Write contract:
// if a snapshot has been published and the entry belongs to a published generation (e.Gen() <= publishedGen),
// the entry is deep-cloned in memory, tagged with publishedGen+1, and installed into s.S.Entries[id] before returning.
// If the entry's full evidence is currently lazily externalized on disk, it is hydrated first so mutations never
// lose non-representative evidence rows.
// Subsequent mutations to the same entry before the next Publish reuse the writable copy with zero extra allocation.
// Call with the store's lock held.
func (s *Store) MutateEntry(id string) *entry.Entry {
	if s == nil || s.S == nil {
		return nil
	}
	e := s.S.Entries[id]
	if e == nil {
		return nil
	}
	s.markColdDirtyLocked(id)
	s.HydrateEntryFullLocked(id)
	e = s.S.Entries[id]
	if s.publishedGen == 0 || e.Gen() > s.publishedGen {
		return e
	}
	cp := e.Clone()
	cp.SetGen(s.publishedGen + 1)
	s.S.Entries[id] = cp
	s.propagateEntryLazyPtrLocked(id, e, cp)
	return cp
}

// PutNewEntry inserts a newly constructed Entry into s.S.Entries, marking it writable in the current generation.
// Call with the store's lock held.
func (s *Store) PutNewEntry(e *entry.Entry) {
	if s == nil || s.S == nil || e == nil || e.ID == "" {
		return
	}
	s.deleteEntryLazyKeysLocked(e.ID)
	if s.publishedGen > 0 {
		e.SetGen(s.publishedGen + 1)
	}
	s.S.Entries[e.ID] = e
	s.markColdDirtyLocked(e.ID)
}

// MutateGraph returns a writable *Graph under the Copy-on-Write contract: if a published snapshot shares the
// current *Graph pointer (graphGen <= publishedGen), it is deep-cloned once for this generation before mutation.
// Call with the store's lock held.
func (s *Store) MutateGraph() *Graph {
	if s == nil || s.S == nil {
		return nil
	}
	_ = s.ensureLedgerLoadedLocked(LedgerDomainGraph)
	s.MarkLedgerDirty(LedgerDomainGraph)
	if s.S.Graph == nil {
		s.S.Graph = &Graph{}
		s.S.Graph.init()
		s.S.Graph.BumpRev()
		if s.publishedGen > 0 {
			s.graphGen = s.publishedGen + 1
		}
		return s.S.Graph
	}
	if s.publishedGen == 0 || s.graphGen > s.publishedGen {
		s.S.Graph.init()
		s.S.Graph.BumpRev()
		return s.S.Graph
	}
	s.S.Graph = cloneGraph(s.S.Graph)
	s.S.Graph.BumpRev()
	s.graphGen = s.publishedGen + 1
	return s.S.Graph
}

// MutateContacts returns a writable Contacts map under the Copy-on-Write contract, cloning once per generation
// if a published snapshot shares the map. Call with the store's lock held.
func (s *Store) MutateContacts() map[string]*entry.Contact {
	if s == nil || s.S == nil {
		return nil
	}
	if s.S.Contacts == nil {
		s.S.Contacts = map[string]*entry.Contact{}
		if s.publishedGen > 0 {
			s.contactsGen = s.publishedGen + 1
		}
		return s.S.Contacts
	}
	if s.publishedGen == 0 || s.contactsGen > s.publishedGen {
		return s.S.Contacts
	}
	s.S.Contacts = cloneContacts(s.S.Contacts)
	s.contactsGen = s.publishedGen + 1
	return s.S.Contacts
}

// MutateProposals returns a writable Proposals slice under the Copy-on-Write contract, cloning once per generation
// if a published snapshot shares the slice. Call with the store's lock held.
func (s *Store) MutateProposals() []*Proposal {
	if s == nil || s.S == nil {
		return nil
	}
	_ = s.ensureLedgerLoadedLocked(LedgerDomainProposals)
	s.MarkLedgerDirty(LedgerDomainProposals)
	if s.publishedGen == 0 || s.proposalsGen > s.publishedGen {
		return s.S.Proposals
	}
	s.S.Proposals = cloneProposals(s.S.Proposals)
	s.proposalsGen = s.publishedGen + 1
	return s.S.Proposals
}

// MutateItems returns a writable Items map under the Copy-on-Write contract, cloning once per generation
// if a published snapshot shares the map (legacy non-sidecar states). Call with the store's lock held.
func (s *Store) MutateItems() map[string]*Item {
	if s == nil || s.S == nil {
		return nil
	}
	if s.S.Items == nil {
		s.S.Items = map[string]*Item{}
		if s.publishedGen > 0 {
			s.itemsGen = s.publishedGen + 1
		}
		return s.S.Items
	}
	if s.publishedGen == 0 || s.itemsGen > s.publishedGen || s.HasItemsSidecar() {
		return s.S.Items
	}
	s.S.Items = cloneItems(s.S.Items)
	s.itemsGen = s.publishedGen + 1
	return s.S.Items
}

// CloneExits returns a deep copy of ex so exit compilation can update Exits without mutating a shared pointer.
func CloneExits(ex *entry.Exits) *entry.Exits {
	if ex == nil {
		return &entry.Exits{Files: map[string]*entry.ExitFile{}}
	}
	cp := &entry.Exits{
		Files:    make(map[string]*entry.ExitFile, len(ex.Files)),
		Adopted:  maps.Clone(ex.Adopted),
		Waiting:  maps.Clone(ex.Waiting),
		Warnings: slices.Clone(ex.Warnings),
	}
	for k, f := range ex.Files {
		if f != nil {
			fc := *f
			cp.Files[k] = &fc
		}
	}
	if len(ex.Projects) > 0 {
		// Projects is capacity-clipped immutable via entry.SealKBProjects; share zero-copy across
		// projections while clipping capacity defensively in case a caller passed an unsealed slice.
		cp.Projects = slices.Clip(ex.Projects)
	}
	return cp
}

// ReadProjection returns a lightweight read-only snapshot projection of s:
//   - Entries shares immutable *entry.Entry pointers via a shallow map copy (protected by Store.MutateEntry CoW);
//   - Graph, Contacts, Proposals, and Items are shared zero-copy as immutable CoW references (protected by
//     Store.MutateGraph / MutateContacts / MutateProposals / MutateItems);
//   - Cold historical domains (Done, Digests, Rejections, Digs, LegacyMemory, Admitted, Triage, Cursors, FastSeen)
//     are omitted (empty/nil);
//   - Remaining small UI/tool metadata is cloned in pure memory without JSON serialization.
//
// Call with the store's lock held.
func (s *State) ReadProjection(now time.Time) *State {
	if s.Graph != nil {
		s.Graph.init()
	}
	out := &State{
		readOnlyProjection:      true,
		Version:                 s.Version,
		MinReaderVersion:        s.MinReaderVersion,
		Installed:               s.Installed,
		SeedsHash:               s.SeedsHash,
		NextPattern:             s.NextPattern,
		NextTrait:               s.NextTrait,
		NextProp:                s.NextProp,
		NextApplied:             s.NextApplied,
		RulesMerged:             s.RulesMerged,
		Reruns:                  slices.Clone(s.Reruns),
		RerunQueue:              slices.Clone(s.RerunQueue),
		ForceReruns:             slices.Clone(s.ForceReruns),
		SeedImports:             cloneSeedImports(s.SeedImports),
		Entries:                 maps.Clone(s.Entries),
		Tombstones:              slices.Clone(s.Tombstones),
		ActiveDays:              slices.Clone(s.ActiveDays),
		Switches:                maps.Clone(s.Switches),
		DirtyRecordings:         maps.Clone(s.DirtyRecordings),
		FastSeen:                maps.Clone(s.FastSeen),
		FastCueTelemetry:        cloneFastCueTelemetry(s.FastCueTelemetry),
		AppliedLiveDelta:        maps.Clone(s.AppliedLiveDelta),
		ForgetEpoch:             s.ForgetEpoch,
		ForgottenSources:        maps.Clone(s.ForgottenSources),
		AuthoritativeReadEpochs: maps.Clone(s.AuthoritativeReadEpochs),
		SessionBackfillVersion:  s.SessionBackfillVersion,
		ProvenanceCacheVersion:  s.ProvenanceCacheVersion,
		Readings:                slices.Clone(s.Readings),
		Exits:                   CloneExits(s.Exits),
		Contacts:                s.Contacts,
		Items:                   s.Items,
		Graph:                   s.Graph,
		quotes:                  s.quotes,
		coldTpl:                 s.coldTpl,
		coldPageable:            s.coldPageable,
		coldStore:               s.coldStore,
		evSidecar:               s.evSidecar,
		evLazy:                  s.evLazy,
		hotSidecar:              s.hotSidecar,
		msSidecar:               s.msSidecar,
		msLazy:                  s.msLazy,
		coldLazy:                s.coldLazy,
		transient:               &serveTransientCache{},
		graphHot:                s.graphHot,
		latestFunnelDay:         s.latestFunnelDay,
		latestFunnelToks:        maps.Clone(s.latestFunnelToks),
		latestFunnelWarmed:      s.latestFunnelWarmed,
		quoteHints:              s.quoteHints,
		quoteHintsWarmed:        s.quoteHintsWarmed,
		s3ReadIssues:            s.s3ReadIssues,
	}
	if len(s.Proposals) > 0 {
		out.Proposals = s.Proposals[:len(s.Proposals):len(s.Proposals)]
	}
	if s.SourceClean != nil {
		sc := *s.SourceClean
		sc.Removed = maps.Clone(sc.Removed)
		out.SourceClean = &sc
	}
	if s.RerunBase != nil {
		rb := *s.RerunBase
		rb.Usable = slices.Clone(rb.Usable)
		out.RerunBase = &rb
	}
	if s.Backfill != nil {
		bf := *s.Backfill
		out.Backfill = &bf
	}
	if s.ModelPause != nil {
		mp := *s.ModelPause
		out.ModelPause = &mp
	}
	if s.Onboarding != nil {
		ob := *s.Onboarding
		ob.Musts = slices.Clone(ob.Musts)
		ob.Focus = slices.Clone(ob.Focus)
		out.Onboarding = &ob
	}
	if len(s.Types) > 0 {
		out.Types = make(map[entry.Facet][]entry.TypeDef, len(s.Types))
		for f, defs := range s.Types {
			out.Types[f] = slices.Clone(defs)
		}
	}
	if len(s.PersonMerges) > 0 {
		out.PersonMerges = make([]entry.PersonMerge, len(s.PersonMerges))
		for i, pm := range s.PersonMerges {
			pm.Persons = slices.Clone(pm.Persons)
			out.PersonMerges[i] = pm
		}
	}
	if len(s.Rhythm) > 0 {
		out.Rhythm = make(map[string]*people.Rhythm, len(s.Rhythm))
		for k, r := range s.Rhythm {
			if r != nil {
				rc := *r
				rc.TheirGaps = slices.Clone(r.TheirGaps)
				rc.UserGaps = slices.Clone(r.UserGaps)
				out.Rhythm[k] = &rc
			}
		}
	}
	if len(s.Sources) > 0 {
		out.Sources = make(map[string]*entry.SourceStatus, len(s.Sources))
		for k, src := range s.Sources {
			if src != nil {
				sc := *src
				out.Sources[k] = &sc
			}
		}
	}
	if len(s.Corrections) > 0 {
		out.Corrections = make([]entry.Correction, len(s.Corrections))
		for i, corr := range s.Corrections {
			corr.Verdicts = slices.Clone(corr.Verdicts)
			out.Corrections[i] = corr
		}
	}
	if len(s.SpeakerChecks) > 0 {
		out.SpeakerChecks = make([]entry.SpeakerCheck, len(s.SpeakerChecks))
		for i, chk := range s.SpeakerChecks {
			if chk.Verdict != nil {
				vc := *chk.Verdict
				chk.Verdict = &vc
			}
			out.SpeakerChecks[i] = chk
		}
	}
	if len(s.SeenSessions) > 0 {
		out.SeenSessions = make(map[string]*SeenSession, len(s.SeenSessions))
		for k, ss := range s.SeenSessions {
			if ss != nil {
				sc := *ss
				out.SeenSessions[k] = &sc
			}
		}
	}
	if len(s.SessionHistory) > 0 {
		out.SessionHistory = make(map[string]*HistoryRead, len(s.SessionHistory))
		for k, hr := range s.SessionHistory {
			if hr != nil {
				hc := *hr
				hc.Gaps = slices.Clone(hr.Gaps)
				out.SessionHistory[k] = &hc
			}
		}
	}
	if len(s.Applied) > 0 {
		out.Applied = make([]*Applied, len(s.Applied))
		for i, ap := range s.Applied {
			if ap != nil {
				ac := *ap
				ac.Before = slices.Clone(ap.Before)
				ac.After = slices.Clone(ap.After)
				ac.Update = slices.Clone(ap.Update)
				ac.Free = slices.Clone(ap.Free)
				out.Applied[i] = &ac
			}
		}
	}
	if len(s.Runs) > 0 {
		out.Runs = make([]*Run, len(s.Runs))
		inlineFrom := max(0, len(s.Runs)-HotRunReportsKeep)
		for i, r := range s.Runs {
			if r != nil {
				rc := *r
				rc.Counts = maps.Clone(r.Counts)
				rc.RecordingByKind = CloneRecordingByKind(r.RecordingByKind)
				rc.Notes = slices.Clone(r.Notes)
				rc.Refusals = slices.Clone(r.Refusals)
				if i < inlineFrom {
					rc.Report = ""
				}
				out.Runs[i] = &rc
			}
		}
	}
	if len(s.Usage) > 0 {
		out.Usage = make([]*Usage, len(s.Usage))
		for i, u := range s.Usage {
			if u != nil {
				uc := *u
				out.Usage[i] = &uc
			}
		}
	}
	if len(s.Funnel) > 0 {
		out.Funnel = make(map[string]Funnel, len(s.Funnel))
		for day, f := range s.Funnel {
			out.Funnel[day] = Funnel{
				Chats:          maps.Clone(f.Chats),
				Tokens:         maps.Clone(f.Tokens),
				Admitted:       f.Admitted,
				Sources:        maps.Clone(f.Sources),
				RecordingKinds: maps.Clone(f.RecordingKinds),
				Tiers:          maps.Clone(f.Tiers),
				TierTokens:     maps.Clone(f.TierTokens),
			}
		}
	}
	if len(s.Samples) > 0 {
		out.Samples = make(map[string][]string, len(s.Samples))
		for k, v := range s.Samples {
			out.Samples[k] = slices.Clone(v)
		}
	}
	if len(s.Judgements) > 0 {
		out.Judgements = make(map[string]*Judgement, len(s.Judgements))
		for k, j := range s.Judgements {
			if j != nil {
				jc := *j
				jc.Evidence = slices.Clone(j.Evidence)
				jc.Flags = slices.Clone(j.Flags)
				out.Judgements[k] = &jc
			}
		}
	}
	if len(s.Rules) > 0 {
		out.Rules = make(map[string]*Rule, len(s.Rules))
		for k, r := range s.Rules {
			if r != nil {
				rc := *r
				rc.Evidence = slices.Clone(r.Evidence)
				rc.Days = slices.Clone(r.Days)
				rc.Flags = slices.Clone(r.Flags)
				out.Rules[k] = &rc
			}
		}
	}
	if len(s.Patterns) > 0 {
		out.Patterns = make(map[string]*Pattern, len(s.Patterns))
		for k, p := range s.Patterns {
			if p != nil {
				pc := *p
				pc.Members = slices.Clone(p.Members)
				pc.Days = slices.Clone(p.Days)
				pc.Weeks = slices.Clone(p.Weeks)
				pc.Chats = slices.Clone(p.Chats)
				pc.Counters = slices.Clone(p.Counters)
				pc.Prior = slices.Clone(p.Prior)
				out.Patterns[k] = &pc
			}
		}
	}
	if len(s.Traits) > 0 {
		out.Traits = make(map[string]*Trait, len(s.Traits))
		for k, tr := range s.Traits {
			if tr != nil {
				tc := *tr
				tc.Patterns = slices.Clone(tr.Patterns)
				tc.Open = slices.Clone(tr.Open)
				out.Traits[k] = &tc
			}
		}
	}
	out.init(now)
	if s.Graph == nil && s.graphHot != nil {
		out.Graph = nil
	}
	return out
}

func cloneSeedImports(in []SeedImport) []SeedImport {
	if len(in) == 0 {
		return nil
	}
	out := make([]SeedImport, len(in))
	for i, si := range in {
		si.Skipped = maps.Clone(si.Skipped)
		out[i] = si
	}
	return out
}

func cloneContacts(in map[string]*entry.Contact) map[string]*entry.Contact {
	out := make(map[string]*entry.Contact, len(in))
	for k, ct := range in {
		if ct != nil {
			cc := *ct
			cc.Ties = maps.Clone(ct.Ties)
			cc.Aliases = slices.Clone(ct.Aliases)
			out[k] = &cc
		}
	}
	return out
}

func cloneProposals(in []*Proposal) []*Proposal {
	if len(in) == 0 {
		if in == nil {
			return nil
		}
		return make([]*Proposal, 0)
	}
	out := make([]*Proposal, len(in))
	for i, p := range in {
		if p != nil {
			pc := *p
			pc.Change = slices.Clone(p.Change)
			pc.Items = slices.Clone(p.Items)
			pc.Evidence = slices.Clone(p.Evidence)
			out[i] = &pc
		}
	}
	return out
}

func cloneItems(in map[string]*Item) map[string]*Item {
	out := make(map[string]*Item, len(in))
	for k, it := range in {
		if it != nil {
			ic := *it
			ic.Evidence = slices.Clone(it.Evidence)
			ic.Flags = slices.Clone(it.Flags)
			ic.Days = slices.Clone(it.Days)
			ic.Weeks = slices.Clone(it.Weeks)
			out[k] = &ic
		}
	}
	return out
}

func cloneGraph(g *Graph) *Graph {
	if g == nil {
		return &Graph{Nodes: map[string]*Node{}, Assertions: map[string]*Assertion{}}
	}
	out := &Graph{
		Nodes:      make(map[string]*Node, len(g.Nodes)),
		Assertions: make(map[string]*Assertion, len(g.Assertions)),
		NextNode:   g.NextNode,
	}
	for k, n := range g.Nodes {
		if n != nil {
			nc := *n
			nc.Refs = slices.Clone(n.Refs)
			nc.Attrs = maps.Clone(n.Attrs)
			if len(n.Aliases) > 0 {
				nc.Aliases = make([]Alias, len(n.Aliases))
				for i, al := range n.Aliases {
					if al.Evidence != nil {
						ec := *al.Evidence
						al.Evidence = &ec
					}
					nc.Aliases[i] = al
				}
			}
			out.Nodes[k] = &nc
		}
	}
	for k, a := range g.Assertions {
		if a != nil {
			ac := *a
			ac.Attrs = maps.Clone(a.Attrs)
			ac.Evidence = slices.Clone(a.Evidence)
			ac.Flags = slices.Clone(a.Flags)
			out.Assertions[k] = &ac
		}
	}
	if len(g.Merges) > 0 {
		out.Merges = make([]*MergeRec, len(g.Merges))
		for i, m := range g.Merges {
			if m != nil {
				mc := *m
				out.Merges[i] = &mc
			}
		}
	}
	return out
}

// internDigest interns a digest's strings and compacts its slices (InternStrings, and the streaming decode per digest).
func internDigest(d *Digest) {
	if d == nil {
		return
	}
	d.Chat = internStr(d.Chat)
	d.Day = internStr(d.Day)
	d.Items = compactNonNilSlice(d.Items)
	d.Points = compactNonNilSlice(d.Points)
	for i := range d.Points {
		d.Points[i].Evidence = internStoreEvidence(d.Points[i].Evidence)
	}
}

// InternEntry interns e's high-repetition read-only strings and compacts its slices in place (the same pass
// InternStrings applies to every entry at load time; the streaming decode applies it to each entry as it is read),
// for entries loaded on demand from the cold tier too.
func InternEntry(e *entry.Entry) {
	internEntryWithPool(e, nil)
}

func internEntryWithPool(e *entry.Entry, coldPool stringPool) {
	if e == nil {
		return
	}
	e.Facet = entry.Facet(internStr(string(e.Facet)))
	e.Grain = entry.Grain(internStr(string(e.Grain)))
	e.Status = entry.Status(internStr(string(e.Status)))
	e.StatusAt = internStr(e.StatusAt)
	e.Effective = internStr(e.Effective)
	e.ValidFrom = internStr(e.ValidFrom)
	e.ValidTo = internStr(e.ValidTo)
	e.Origin = entry.Origin(internStr(string(e.Origin)))
	e.OriginVersion = internStr(e.OriginVersion)
	e.Type = internStr(e.Type)
	e.Domain = internStr(e.Domain)
	e.Person = internStr(e.Person)
	e.Part = internStr(e.Part)
	e.Subject = internStr(e.Subject)
	e.Predicate = internStr(e.Predicate)
	e.Target = internStr(e.Target)
	e.Parent = internStr(e.Parent)
	e.MergedInto = internStr(e.MergedInto)
	e.First = internStr(e.First)
	e.Last = internStr(e.Last)
	e.Updated = internStr(e.Updated)
	e.Sensitive = internStr(e.Sensitive)
	e.OriginSpace = internStr(e.OriginSpace)
	e.MemoryClass = entry.MemoryClass(internStr(string(e.MemoryClass)))
	e.MemoryClassV06 = entry.MemoryClass(internStr(string(e.MemoryClassV06)))
	e.Clock = entry.ClockKind(internStr(string(e.Clock)))
	e.LedgerRef = internStr(e.LedgerRef)
	e.TrustLevel = internStr(e.TrustLevel)
	e.Impact.Moment = internStr(e.Impact.Moment)
	e.Impact.Object = internStr(e.Impact.Object)

	e.Evidence = compactNonNilSlice(e.Evidence)
	for i := range e.Evidence {
		ev := &e.Evidence[i]
		ev.Source = internStr(ev.Source)
		ev.Ref = internStr(ev.Ref)
		ev.Day = internStr(ev.Day)
		ev.Speaker = internStr(ev.Speaker)
		ev.Who = internStr(ev.Who)
		ev.Role = internStr(ev.Role)
		ev.SessionClass = entry.SessionClass(internStr(string(ev.SessionClass)))
		ev.Authority = entry.SpeakerAuthority(internStr(string(ev.Authority)))
		ev.ReportedBy = internStr(ev.ReportedBy)
		ev.Workspace = internStr(ev.Workspace)
		ev.Space = internStr(ev.Space)
		ev.SourceRev = internStr(ev.SourceRev)
	}
	e.Scopes = compactSlice(e.Scopes)
	for i := range e.Scopes {
		e.Scopes[i].Kind = internStr(e.Scopes[i].Kind)
		e.Scopes[i].Name = internStr(e.Scopes[i].Name)
	}
	e.Categories = compactSlice(e.Categories)
	for i := range e.Categories {
		e.Categories[i].Name = internStr(e.Categories[i].Name)
		e.Categories[i].By = internStr(e.Categories[i].By)
	}
	e.CatsRemoved = compactSlice(e.CatsRemoved)
	for i := range e.CatsRemoved {
		e.CatsRemoved[i] = internStr(e.CatsRemoved[i])
	}
	e.Flags = compactSlice(e.Flags)
	for i := range e.Flags {
		e.Flags[i] = internStr(e.Flags[i])
	}
	e.ActiveDays = compactSlice(e.ActiveDays)
	for i := range e.ActiveDays {
		e.ActiveDays[i] = internStr(e.ActiveDays[i])
	}
	e.Kinds = compactSlice(e.Kinds)
	for i := range e.Kinds {
		e.Kinds[i] = internStr(e.Kinds[i])
	}
	e.ObservedSceneTypes = compactSlice(e.ObservedSceneTypes)
	for i := range e.ObservedSceneTypes {
		e.ObservedSceneTypes[i] = internStr(e.ObservedSceneTypes[i])
	}
	e.ObservedUserWeeks = compactSlice(e.ObservedUserWeeks)
	for i := range e.ObservedUserWeeks {
		e.ObservedUserWeeks[i] = internStr(e.ObservedUserWeeks[i])
	}
	e.Members = compactSlice(e.Members)
	if coldPool != nil {
		for i := range e.Members {
			e.Members[i] = coldPool.intern(e.Members[i])
		}
	}
	e.Counters = compactSlice(e.Counters)
	e.Situations = compactSlice(e.Situations)
	for i := range e.Situations {
		e.Situations[i] = internStr(e.Situations[i])
	}
	e.Verdicts = compactSlice(e.Verdicts)
	for i := range e.Verdicts {
		e.Verdicts[i].Mark = internStr(e.Verdicts[i].Mark)
		e.Verdicts[i].By = internStr(e.Verdicts[i].By)
	}
	internMemberSummaryWithPool(e.MemberSummary, coldPool)
	internClaims(e.Claims)
}

func internClaims(c *entry.Claims) {
	if c == nil {
		return
	}
	c.G = compactNonNilSlice(c.G)
	for i := range c.G {
		g := &c.G[i]
		g.K.Ss = internStr(g.K.Ss)
		g.K.B = internStr(g.K.B)
		g.K.R = internStr(g.K.R)
		g.K.Sc = compactSlice(g.K.Sc)
		for j := range g.K.Sc {
			g.K.Sc[j].K = internStr(g.K.Sc[j].K)
			g.K.Sc[j].N = internStr(g.K.Sc[j].N)
		}
		g.K.To = compactSlice(g.K.To)
		for j := range g.K.To {
			g.K.To[j] = internStr(g.K.To[j])
		}
		if g.K.T != nil {
			g.K.T.F = internStr(g.K.T.F)
			g.K.T.U = internStr(g.K.T.U)
			g.K.T.H = internStr(g.K.T.H)
		}
		g.SN = compactSlice(g.SN)
		for j := range g.SN {
			g.SN[j] = internStr(g.SN[j])
		}
		g.P = compactNonNilSlice(g.P)
		for j := range g.P {
			p := &g.P[j]
			p.S = internStr(p.S)
			p.RK = internStr(p.RK)
			p.T = internStr(p.T)
			p.Sp = internStr(p.Sp)
			p.Ws = internStr(p.Ws)
			p.Cls = internStr(p.Cls)
			p.Au = internStr(p.Au)
			p.Ro = internStr(p.Ro)
			p.Era = internStr(p.Era)
		}
		g.U = compactNonNilSlice(g.U)
		for j := range g.U {
			u := &g.U[j]
			u.R = internStr(u.R)
			u.X = compactNonNilSlice(u.X)
			for k := range u.X {
				if len(u.X[k].D) == 12 && strings.HasSuffix(u.X[k].D, ":0") {
					u.X[k].D = internStr(u.X[k].D)
				}
			}
			if len(u.C) == 12 && strings.HasSuffix(u.C, ":0") {
				u.C = internStr(u.C)
			}
		}
	}
}
