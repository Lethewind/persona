package portrait

import (
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// ExportView returns the Stage-0 frozen read-only entry.PortraitExportView snapshot for downstream
// consumers (internal/memsrc resident compilation and memory.entries, UI pages) with zero circular imports.
//
// Invariants enforced on every exported view:
//   - Rejected claims are excluded.
//   - Guardrail claims carry GuardrailExempt=true and empty Categories.
//   - General dimension claims carry empty Categories and GuardrailExempt=false.
//   - Sensitive dimension claims (dimensions 7–10) carry exact non-empty Categories and GuardrailExempt=false.
//   - BioOverview never carries ops/collab rules or contaminated text.
func (p *Portrait) ExportView() entry.PortraitExportView {
	if p == nil {
		return entry.PortraitExportView{}
	}
	view := entry.PortraitExportView{
		GeneratedAt: p.GeneratedAt,
		DataThrough: p.DataThrough,
		BioOverview: cleanLine(p.BioOverview),
	}
	if len(p.BioSentences) > 0 {
		view.BioSentences = make([]entry.PortraitBioSentence, 0, len(p.BioSentences))
		for _, bs := range p.BioSentences {
			if txt := cleanLine(bs.Text); txt != "" {
				view.BioSentences = append(view.BioSentences, entry.PortraitBioSentence{
					Text:     txt,
					ClaimIDs: slices.Clone(bs.ClaimIDs),
				})
			}
		}
	}
	for _, sec := range p.Sections {
		spec, ok := DimSpecOf(sec.Dimension)
		if !ok {
			continue
		}
		for _, cl := range sec.Claims {
			if cl.Status == entry.PortraitStatusRejected {
				continue
			}
			shown := cleanLine(cl.Shown())
			if shown == "" {
				continue
			}
			ec := entry.PortraitExportClaim{
				ID:              cl.ID,
				Dimension:       spec.Key,
				Text:            shown,
				Status:          cl.Status,
				SourceKind:      cl.SourceKind,
				Confidence:      cl.Confidence,
				GuardrailExempt: spec.Group == GroupGuardrails,
				OriginSpace:     cl.OriginSpace,
				EvidenceIDs:     slices.Clone(cl.EvidenceIDs),
				Subjects:        exportSubjects(spec, cl),
				UpdatedAt:       cl.UpdatedAt,
				LedgerRef:       strings.TrimSpace(cl.LedgerRef),
				UserEdited:      cl.SourceKind == SourceUserEdited || (cl.UserEdit != nil && strings.TrimSpace(cl.UserEdit.Text) != ""),
			}
			switch spec.Group {
			case GroupGuardrails:
				ec.GuardrailExempt = true
				ec.Categories = nil
				if !p.PreserveGuardrailOrigin {
					ec.OriginSpace = ""
				}
			case GroupGeneral:
				ec.GuardrailExempt = false
				ec.Categories = nil
			case GroupSensitive:
				ec.GuardrailExempt = false
				ec.Categories = normalizeSensitiveCategories(spec.Key, cl.Categories)
			}
			view.Claims = append(view.Claims, ec)
		}
	}
	return view
}

func exportSubjects(spec DimSpec, cl PortraitClaim) []string {
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || slices.Contains(out, s) {
			return
		}
		out = append(out, s)
	}
	add("我的画像")
	add(spec.TitleZH)
	add(spec.Key)
	for _, s := range cl.Subjects {
		add(s)
	}
	return out
}

// StandingGuardrails returns confirmed anti-misread guardrail claims eligible for the Band 1A [界] floor slot.
func (p *Portrait) StandingGuardrails() []PortraitClaim {
	sec, ok := p.Section(entry.PortraitDimGuardrails)
	if !ok {
		return nil
	}
	var out []PortraitClaim
	for _, cl := range sec.Claims {
		if cl.Status == entry.PortraitStatusConfirmed && cl.GuardrailExempt && len(cl.Categories) == 0 {
			out = append(out, cl)
		}
	}
	return out
}

// StandingCoreClaims returns confirmed non-sensitive claims from identity_stage and communication_cognition
// eligible for Band 1B [画] standing compilation.
func (p *Portrait) StandingCoreClaims() []PortraitClaim {
	var out []PortraitClaim
	for _, dim := range []string{entry.PortraitDimIdentityStage, entry.PortraitDimCommunicationCognition} {
		sec, ok := p.Section(dim)
		if !ok {
			continue
		}
		for _, cl := range sec.Claims {
			if cl.Status == entry.PortraitStatusConfirmed && len(cl.Categories) == 0 {
				out = append(out, cl)
			}
		}
	}
	return out
}

// PendingClaims returns all proposed (unconfirmed, non-rejected) claims across all 10 dimensions.
func (p *Portrait) PendingClaims() []PortraitClaim {
	if p == nil {
		return nil
	}
	var out []PortraitClaim
	for _, sec := range p.Sections {
		for _, cl := range sec.Claims {
			if cl.Status == entry.PortraitStatusProposed {
				out = append(out, cl)
			}
		}
	}
	return out
}
