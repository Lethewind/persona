package memoryapp

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/proto"
)

// Selection roles retain the existing manager assembly roles.
const (
	RoleStanding = iota + 1
	RoleRecall
	RoleHandOff
	RoleHandOffRules
	RoleInbox
)
const (
	StandingSpaceMax    = 1536
	StandingPersonalMax = 1536
	StandingDefault     = 4096
	StandingCeiling     = 4096
)

// Assembly holds the manager's verified scope and memory policy for one selection.
type Assembly struct {
	scene             Scene
	role              int
	space             string
	spaceKnown        bool
	topic             []string
	topicKnown        bool
	query             string
	extensionStanding int
	memoryCheck       bool
	memoryPlace       [4]string
	memoryMain        bool
	memoryRole        string
	memoryNow         time.Time
	memoryLang        string
	memoryTodoClosed  func(string) bool
	renderStanding    bool
}

func NewAssembly(scene Scene, role int, query string) Assembly {
	return Assembly{scene: scene, role: role, query: query}
}
func (f Assembly) WithSource(space string, known bool, topic []string, topicKnown bool) Assembly {
	f.space, f.spaceKnown, f.topic, f.topicKnown = space, known, topic, topicKnown
	return f
}
func (f Assembly) WithMemory(check bool, place [4]string, main bool, role string, now time.Time, lang string, closed func(string) bool) Assembly {
	f.memoryCheck, f.memoryPlace, f.memoryMain, f.memoryRole, f.memoryNow, f.memoryLang, f.memoryTodoClosed = check, place, main, role, now, lang, closed
	return f
}
func (f Assembly) WithBudget(budget int, rendered bool) Assembly {
	f.extensionStanding, f.renderStanding = budget, rendered
	return f
}
func SelectEntries(entries []proto.AssistantEntry, f Assembly, info func(proto.AssistantEntry) sceneuse.InfoUse, rule func(sceneuse.InfoUse, sceneuse.Scene) sceneuse.UsageRule) ([]proto.AssistantEntry, []string) {
	var selected []proto.AssistantEntry
	var sensitive []string
	spaceLeft, personalLeft, handOffLeft := StandingSpaceMax, StandingPersonalMax, HandoffFactMax
	extStandingLeft, extHandOffLeft := cmp.Or(min(f.extensionStanding, StandingCeiling), StandingDefault), HandoffFactMax
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		u := info(e)
		ext := strings.HasPrefix(string(e.ID), ExtensionEntryIDPrefix)
		if ext {
			e.Scope.Executor = MemoryExecutor(e, f.memoryCheck, f.memoryRole)
		}
		if !entryCarried(e, u, f, rule) {
			continue
		}
		if ext && f.memoryCheck {
			// The tail is appended before sizing; an over-budget entry is skipped whole, never truncated.
			e.Text += ProvenanceTail(e.Where, f.memoryPlace, f.memoryMain, f.memoryLang)
		}
		size := len(e.Text)
		var left *int
		switch {
		case ext && f.role == RoleStanding && f.renderStanding:
			// Rendered selection charges heading and row IDs in one pass below.
		case ext && (f.role == RoleStanding || f.role == RoleHandOffRules):
			left = &extStandingLeft
		case f.role == RoleStanding && EntryScene(u, f) == sceneuse.SceneSourceTrack:
			left = &spaceLeft
		case f.role == RoleStanding:
			left = &personalLeft
		case f.role == RoleHandOff && ext:
			left = &extHandOffLeft
		case f.role == RoleHandOff || f.role == RoleHandOffRules:
			left = &handOffLeft
		}
		if left != nil {
			if size > *left {
				continue
			}
			*left -= size
		}
		selected = append(selected, e)
		if u.Sensitive() {
			sensitive = append(sensitive, string(e.ID))
		}
	}
	slices.Reverse(selected)
	slices.Reverse(sensitive)
	return selected, sensitive
}

// entryScene is source-track for the same track, elsewhere otherwise; hand-off and RoleInbox have fixed scenes.
func EntryScene(info sceneuse.InfoUse, f Assembly) sceneuse.Scene {
	switch f.role {
	case RoleHandOff, RoleHandOffRules:
		return sceneuse.SceneHandOff
	case RoleInbox:
		return sceneuse.SceneOthers
	}
	if f.spaceKnown && info.SourceTrack == f.space {
		return sceneuse.SceneSourceTrack
	}
	return sceneuse.SceneElsewhere
}

// entryCarried: entry e, of info, goes where f says, by usage's rule for its scene.
func entryCarried(e proto.AssistantEntry, info sceneuse.InfoUse, f Assembly, rule func(sceneuse.InfoUse, sceneuse.Scene) sceneuse.UsageRule) bool {
	if !f.scene.Applicable(e, f.role == RoleStanding, f.memoryCheck, f.memoryPlace, f.memoryMain, f.memoryRole, f.memoryNow, f.memoryTodoClosed) {
		return false
	}
	switch rule(info, EntryScene(info, f)) {
	case sceneuse.UsageAllow:
		// Its own track's, or a general entry the RoleInbox's helper may use: there only when the message bears on it.
		return f.role != RoleInbox || EntryRelevant(e, f.query)
	case sceneuse.UsageRelevant:
		return f.role == RoleRecall || f.role == RoleHandOffRules ||
			(f.role == RoleStanding && (e.Scope.Personal || strings.HasPrefix(string(e.ID), ExtensionEntryIDPrefix) && (f.scene.HasDomain() || e.Where != nil && e.Where.Mode == proto.AssistantEntryApplicabilityLimited))) ||
			(f.role == RoleHandOff && EntryRelevant(e, f.query))
	case sceneuse.UsageMinimal: // sensitive, elsewhere: recalled when on topic, never standing
		return f.role == RoleRecall && OnTopic(info.Categories, info.Known, f.topicKnown, f.topic)
	case sceneuse.UsageConfirm: // sensitive, handed out (after the owner confirmed a plan on its topic) or sent to others (never)
		return (f.role == RoleHandOff || f.role == RoleHandOffRules) && OnTopic(info.Categories, info.Known, f.topicKnown, f.topic)
	}
	return false
}

// SelectEntities keeps known non-sensitive extension memory within the same verified scene.
func SelectEntities(entries []Entry, f Assembly, info func(proto.AssistantEntry) sceneuse.InfoUse, rule func(sceneuse.InfoUse, sceneuse.Scene) sceneuse.UsageRule) []Entry {
	if len(entries) == 0 {
		return nil
	}
	var out []Entry
	for _, e := range entries {
		if !f.scene.Includes(e) {
			continue
		}
		ae := e.Assistant(f.memoryLang)

		ae.Scope.Executor = MemoryExecutor(ae, f.memoryCheck, f.memoryRole)
		if !f.scene.Applicable(ae, false, f.memoryCheck, f.memoryPlace, f.memoryMain, f.memoryRole, f.memoryNow, f.memoryTodoClosed) {
			continue
		}
		u := info(ae)
		if !u.Known || u.Sensitive() {
			continue
		}
		use := rule(u, EntryScene(u, f))
		if use != sceneuse.UsageAllow && use != sceneuse.UsageRelevant {
			continue
		}
		out = append(out, e)
	}
	return out
}

// EntrySource is the existing ledger page reader.
type EntrySource interface {
	NewestAssistantEntries(context.Context, proto.AssistantEntriesParams, bool) (proto.AssistantEntriesResult, error)
}

// ReadEntries reads at most ten active ledger pages, retaining their original order.
func ReadEntries(ctx context.Context, src EntrySource, p proto.AssistantEntriesParams, personal bool) ([]proto.AssistantEntry, error) {
	if src == nil {
		return nil, nil
	}
	p.Status, p.Limit, p.After = "active", 200, ""
	var out []proto.AssistantEntry
	var err error
	for range 10 {
		var res proto.AssistantEntriesResult
		if res, err = src.NewestAssistantEntries(ctx, p, personal); err != nil {
			break
		}
		out = append(out, res.Entries...)
		if !res.HasMore || res.After == "" {
			break
		}
		p.After = res.After
	}
	slices.Reverse(out)
	return out, err
}

// Sources joins independently classified ledger and extension entries without merging their policies.
func Sources(ledger []proto.AssistantEntry, ext []Entry, scene Scene, lang string, ledgerUse, extUse func(proto.AssistantEntry) sceneuse.InfoUse) ([]proto.AssistantEntry, func(proto.AssistantEntry) sceneuse.InfoUse) {
	extEntries := scene.Entries(ext, lang)
	if len(extEntries) == 0 {
		return ledger, ledgerUse
	}
	return append(extEntries, ledger...), func(e proto.AssistantEntry) sceneuse.InfoUse {
		if strings.HasPrefix(string(e.ID), ExtensionEntryIDPrefix) {
			return extUse(e)
		}
		return ledgerUse(e)
	}
}
