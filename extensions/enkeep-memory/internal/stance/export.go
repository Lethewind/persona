package stance

import (
	"fmt"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// ExportViews projects all active and tentative_unverified records in st into
// immutable entry.StanceExportView slices suitable for Live.Snapshot().Stances
// and memsrc dynamic recall. Superseded, retired, and superseded-target records
// are excluded. Order is deterministic (rank desc, updated_at desc, id asc).
func ExportViews(st *State) []entry.StanceExportView {
	if st == nil {
		return nil
	}
	active := st.ActiveRecords()
	if len(active) == 0 {
		return nil
	}
	out := make([]entry.StanceExportView, 0, len(active))
	for _, r := range active {
		if r == nil {
			continue
		}
		out = append(out, ExportViewFromRecord(*r))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Rank != out[j].Rank {
			return out[i].Rank > out[j].Rank
		}
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ExportViewFromRecord builds one immutable entry.StanceExportView from r.
func ExportViewFromRecord(r Record) entry.StanceExportView {
	verified := r.HasVerifiedSelfSource() && r.Status != StatusTentativeUnverified
	rank := computeRecallRank(r, verified)
	subjects := buildExportSubjects(r)
	whereView, executors := exportWhere(r)
	validFrom := earliestSourceDay(r)
	srcRef := primarySourceRef(r)

	return entry.StanceExportView{
		ID:              r.ID,
		Layer:           r.Layer,
		Domain:          normalizeDomain(r.Domain),
		Topic:           strings.TrimSpace(r.Topic),
		Text:            renderExportText(r, verified),
		Subjects:        subjects,
		Rank:            rank,
		Status:          StatusActive, // wire status in dynamic recall pool
		Supersedes:      strings.TrimSpace(r.Supersedes),
		OriginSpace:     strings.TrimSpace(r.OriginSpace),
		Where:           whereView,
		Executors:       executors,
		ValidFrom:       validFrom,
		SourceRef:       srcRef,
		UpdatedAt:       strings.TrimSpace(r.UpdatedAt),
		SpeakerVerified: verified,
		Confidence:      r.Confidence,
		RecordStatus:    r.Status,
	}
}

func computeRecallRank(r Record, verified bool) int {
	if !verified || r.Status == StatusTentativeUnverified {
		return RankUnverifiedMin
	}
	corroborated := countVerifiedDistinctRefs(r.SourceRefs) >= 2
	var rank int
	switch r.Confidence {
	case ConfidenceHigh:
		if r.Layer == LayerDomainPrinciple {
			rank = RankHighPrinciple
		} else {
			rank = RankHighStance
		}
		if corroborated {
			rank += 10
		}
	case ConfidenceMedium:
		if r.Layer == LayerDomainPrinciple {
			rank = RankMediumBase
		} else {
			rank = RankMediumStance
		}
		if corroborated {
			rank += 5
		}
	default:
		rank = RankTentativeSelf
	}
	if rank < RankUnverifiedMin {
		rank = RankUnverifiedMin
	}
	if rank > RankHighMax {
		rank = RankHighMax
	}
	return rank
}

func renderExportText(r Record, verified bool) string {
	var b strings.Builder
	if !verified || r.Status == StatusTentativeUnverified {
		b.WriteString("[未核实说话人·参考] ")
	}
	if r.IsStaleOnly() {
		b.WriteString("[快照过期] ")
	}
	topic := strings.TrimSpace(r.Topic)
	summary := strings.TrimSpace(r.StanceSummary)
	if topic != "" && !strings.HasPrefix(strings.ToLower(summary), strings.ToLower(topic)) {
		b.WriteString(topic)
		b.WriteString("：")
	}
	b.WriteString(summary)
	if rp := strings.TrimSpace(r.ReasoningPrinciple); rp != "" {
		b.WriteString("｜依据：")
		b.WriteString(rp)
	}
	if ce := strings.TrimSpace(r.Counterexample); ce != "" {
		b.WriteString("｜边界：")
		b.WriteString(ce)
	}
	if ref := primarySourceRef(r); ref != "" {
		b.WriteString(fmt.Sprintf("（引自 %s）", ref))
	}
	if !verified || r.Status == StatusTentativeUnverified {
		b.WriteString("（来源未标说话人，引用须向用户确认）")
	}
	return strings.TrimSpace(b.String())
}

func buildExportSubjects(r Record) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		key := strings.ToLower(s)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, s)
	}
	add(r.Topic)
	for _, al := range r.TopicAliases {
		add(al)
	}
	for _, p := range r.Projects {
		if slug := strings.ToLower(strings.TrimSpace(p)); slug != "" {
			add("scope:project:" + slug)
		}
	}
	for _, e := range r.Entities {
		add(e)
	}
	if dom := normalizeDomain(r.Domain); dom != "" {
		add("track:" + dom)
	}
	if r.Layer != "" {
		add("layer:" + r.Layer)
	}
	return out
}

func exportWhere(r Record) (*entry.StanceWhereView, []string) {
	w := r.Where
	if w == nil {
		w = deriveDefaultWhere(r.Projects, r.OriginSpace)
	}
	if w == nil {
		return &entry.StanceWhereView{Mode: WhereModeAny}, nil
	}
	convert := func(in []WherePlace) []entry.StancePlaceRef {
		if len(in) == 0 {
			return nil
		}
		res := make([]entry.StancePlaceRef, 0, len(in))
		for _, p := range in {
			res = append(res, entry.StancePlaceRef{
				Kind: p.Kind,
				ID:   p.ID,
				Name: p.Name,
			})
		}
		return res
	}
	view := &entry.StanceWhereView{
		Mode:       w.Mode,
		Places:     convert(w.Places),
		Excluded:   convert(w.Excluded),
		Reincluded: convert(w.Reincluded),
	}
	if view.Mode == "" {
		view.Mode = WhereModeAny
	}
	return view, validExecutors(w.Executors)
}

func earliestSourceDay(r Record) string {
	var best string
	for _, ref := range r.SourceRefs {
		d := strings.TrimSpace(ref.Day)
		if len(d) >= 10 {
			d = d[:10]
			if best == "" || d < best {
				best = d
			}
		}
	}
	if best != "" {
		return best
	}
	if len(r.UpdatedAt) >= 10 {
		return r.UpdatedAt[:10]
	}
	return ""
}

func primarySourceRef(r Record) string {
	for _, ref := range r.SourceRefs {
		if ref.Ref != "" {
			if ref.Locator != "" {
				return ref.Ref + "#" + ref.Locator
			}
			return ref.Ref
		}
	}
	return ""
}
