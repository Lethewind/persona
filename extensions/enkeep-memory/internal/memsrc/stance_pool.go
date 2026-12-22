package memsrc

import (
	"hash"
	"hash/fnv"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	stanceRecallMinRank = 860
	stanceRecallMaxRank = 940
)

func stancesFingerprint(views []entry.StanceExportView) [16]byte {
	h := fnv.New128a()
	hashInt(h, len(views))
	for _, v := range views {
		hashString(h, v.ID)
		hashString(h, v.Layer)
		hashString(h, v.Domain)
		hashString(h, v.Topic)
		hashString(h, v.Text)
		hashInt(h, v.Rank)
		hashString(h, v.Status)
		hashString(h, v.Supersedes)
		hashString(h, v.OriginSpace)
		hashString(h, v.ValidFrom)
		hashString(h, v.SourceRef)
		hashString(h, v.UpdatedAt)
		hashBool(h, v.SpeakerVerified)
		hashString(h, v.Confidence)
		hashString(h, v.RecordStatus)
		hashStrings(h, v.Subjects)
		hashStrings(h, v.Executors)
		if v.Where != nil {
			hashBool(h, true)
			hashString(h, v.Where.Mode)
			hashStancePlaces(h, v.Where.Places)
			hashStancePlaces(h, v.Where.Excluded)
			hashStancePlaces(h, v.Where.Reincluded)
		} else {
			hashBool(h, false)
		}
	}
	var out [16]byte
	copy(out[:], h.Sum(nil))
	return out
}

func hashStancePlaces(h hash.Hash, ps []entry.StancePlaceRef) {
	hashInt(h, len(ps))
	for _, p := range ps {
		hashString(h, p.Kind)
		hashString(h, p.ID)
		hashString(h, p.Name)
	}
}

// stancePoolItems converts read-only entry.StanceExportView projections into
// dynamic non-standing recall pool items (standing=false, status=active,
// rank clamped to [860, 940]). Stance entries NEVER enter the standing nucleus.
// Where/Who/When applicability fields are emitted ONLY when wireBacking is true
// (matching the wire_applicability capability gate used by ledger and portrait items).
func stancePoolItems(st *store.State, views []entry.StanceExportView, seenIDs map[string]bool, wireBacking bool) []item {
	if len(views) == 0 {
		return nil
	}
	// Defensive supersession filter: if an active view supersedes an older ID,
	// exclude the superseded target from the dynamic recall pool.
	superseded := make(map[string]bool)
	for _, v := range views {
		if sup := strings.TrimSpace(v.Supersedes); sup != "" {
			superseded[sup] = true
		}
	}

	out := make([]item, 0, len(views))
	localSeen := make(map[string]bool, len(views))
	for _, v := range views {
		id := strings.TrimSpace(v.ID)
		if !validEntryID(id) || seenIDs[id] || localSeen[id] || superseded[id] {
			continue
		}
		if st != nil && st.Entries != nil && st.Entries[id] != nil {
			continue
		}
		layer := strings.ToLower(strings.TrimSpace(v.Layer))
		if layer != WireLayerStance && layer != WireLayerDomainPrinciple {
			continue
		}
		text := clip(strings.TrimSpace(v.Text), MaxText)
		if text == "" {
			continue
		}
		rank := v.Rank
		if rank < stanceRecallMinRank {
			rank = stanceRecallMinRank
		}
		if rank > stanceRecallMaxRank {
			rank = stanceRecallMaxRank
		}
		dom := strings.ToLower(strings.TrimSpace(v.Domain))
		switch dom {
		case WireDomainWork, WireDomainLife, WireDomainHealth, WireDomainGeneral:
		default:
			dom = WireDomainGeneral
		}
		originSpace := strings.TrimSpace(v.OriginSpace)
		if !spaceRe.MatchString(originSpace) {
			originSpace = ""
		}

		sv := v.SpeakerVerified
		e := Entry{
			ID:              id,
			Text:            text,
			Facet:           string(entry.Judgement),
			Status:          "active",
			OriginSpace:     originSpace,
			Standing:        false,
			Rank:            rank,
			Subjects:        slices.Clone(v.Subjects),
			Layer:           layer,
			Domain:          dom,
			Topic:           strings.TrimSpace(v.Topic),
			SourceRef:       strings.TrimSpace(v.SourceRef),
			UpdatedAt:       strings.TrimSpace(v.UpdatedAt),
			SpeakerVerified: &sv,
			Supersedes:      strings.TrimSpace(v.Supersedes),
		}
		if wireBacking {
			e.Where = convertStanceWhere(v.Where)
			e.Who = convertStanceWho(v.Executors)
			e.When = convertStanceWhen(v.ValidFrom)
		}
		lastDay := ""
		if len(v.UpdatedAt) >= 10 {
			lastDay = v.UpdatedAt[:10]
		} else if len(v.ValidFrom) >= 10 {
			lastDay = v.ValidFrom[:10]
		}
		localSeen[id] = true
		out = append(out, item{
			x:        &e,
			standing: false,
			rank:     rank,
			last:     lastDay,
		})
	}
	return out
}

func convertStanceWhere(w *entry.StanceWhereView) *settle.WireWhere {
	if w == nil {
		return nil
	}
	mode := strings.ToLower(strings.TrimSpace(w.Mode))
	switch mode {
	case settle.WireModeAny, settle.WireModeLimited, settle.WireModeUnstated:
	default:
		if len(w.Places) > 0 {
			mode = settle.WireModeLimited
		} else {
			mode = settle.WireModeAny
		}
	}
	conv := func(in []entry.StancePlaceRef) []settle.WirePlace {
		if len(in) == 0 {
			return nil
		}
		res := make([]settle.WirePlace, 0, len(in))
		for _, p := range in {
			k := strings.ToLower(strings.TrimSpace(p.Kind))
			switch k {
			case settle.WirePlaceSystem, settle.WirePlaceSpace, settle.WirePlaceProject, settle.WirePlaceTask:
				if id := strings.TrimSpace(p.ID); id != "" {
					res = append(res, settle.WirePlace{Kind: k, ID: id, Name: strings.TrimSpace(p.Name)})
				}
			}
		}
		return res
	}
	out := &settle.WireWhere{
		Mode:       mode,
		Places:     conv(w.Places),
		Excluded:   conv(w.Excluded),
		Reincluded: conv(w.Reincluded),
	}
	if out.Mode == settle.WireModeLimited && len(out.Places) == 0 {
		out.Mode = settle.WireModeAny
	}
	return out
}

func convertStanceWho(executors []string) *settle.WireWho {
	if len(executors) == 0 {
		return nil
	}
	var out []string
	for _, ex := range executors {
		e := strings.ToLower(strings.TrimSpace(ex))
		switch e {
		case "main", "leader", "worker", "background":
			if !slices.Contains(out, e) {
				out = append(out, e)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return &settle.WireWho{Mode: settle.WireModeLimited, Executors: out}
}

func convertStanceWhen(validFrom string) *settle.WireWhen {
	vf := strings.TrimSpace(validFrom)
	if vf == "" {
		return nil
	}
	return &settle.WireWhen{Mode: settle.WireModeLimited, Start: vf}
}
