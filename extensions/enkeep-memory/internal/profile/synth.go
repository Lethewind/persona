package profile

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// synthMaxTokens bounds the reply with enough headroom for six facets of two or three sentences, the overview, and
// the recent highlights in Chinese; a truncated reply falls back to the strung-together summary.
const synthMaxTokens = 4000

//go:embed synth.md
var synthPrompt string

//go:embed synth.schema.json
var synthSchema json.RawMessage

type synthInput struct {
	Language    string         `json:"language"`
	Recent      []string       `json:"recent,omitempty"`
	Sections    []synthInFacet `json:"sections"`
	RetryNotice string         `json:"retry_notice,omitempty"`
}

type synthInFacet struct {
	Facet  string  `json:"facet"`
	Points []Point `json:"points"`
}

type synthOutput struct {
	Overview string            `json:"overview"`
	Sections map[string]string `json:"sections"`
	Recent   *[]string         `json:"recent"`
}

func synthOutputContaminated(parsed synthOutput, lang string) bool {
	if norm.HasScriptContamination(cleanLine(parsed.Overview), lang) {
		return true
	}
	for _, s := range parsed.Sections {
		if norm.HasScriptContamination(cleanLine(s), lang) {
			return true
		}
	}
	if parsed.Recent != nil {
		for _, r := range *parsed.Recent {
			if norm.HasScriptContamination(cleanLine(r), lang) {
				return true
			}
		}
	}
	return false
}

// synthesize polishes the general (non-sensitive) overview and six-facet summaries with a model call.
// Sensitive sections are never sent to the model here.
// If the reply contains unexpected non-target script bleed (norm.HasScriptContamination), synthesize retries once
// with an explicit purity reminder and falls back cleanly to the deterministic text for any remaining contamination.
func synthesize(ctx context.Context, m model.Model, tier model.Tier, base *Summary, lang string) (*Summary, error) {
	if lang == "" {
		lang = "zh-Hans"
	}
	if tier == "" {
		tier = model.Small
	}
	var baseSections []synthInFacet
	for _, sec := range base.Sections {
		if len(sec.Points) == 0 {
			continue
		}
		baseSections = append(baseSections, synthInFacet{
			Facet:  string(sec.Facet),
			Points: sec.Points,
		})
	}
	if len(baseSections) == 0 {
		return base, nil
	}

	var parsed synthOutput
	var gotParsed bool
	for attempt := 0; attempt < 2; attempt++ {
		in := synthInput{
			Language: lang,
			Recent:   base.Recent,
			Sections: baseSections,
		}
		if attempt > 0 {
			in.RetryNotice = fmt.Sprintf(
				"Previous reply contained unexpected foreign-script characters. Rewrite strictly in %s with zero foreign script bleed.",
				lang,
			)
		}
		rawIn, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		resp, err := m.Complete(ctx, model.Request{
			Step:      "profile_summary",
			Tier:      tier,
			System:    synthPrompt,
			User:      string(rawIn),
			MaxTokens: synthMaxTokens,
			Schema:    synthSchema,
		})
		if err != nil {
			return nil, err
		}
		var cand synthOutput
		if err := json.Unmarshal([]byte(strings.TrimSpace(resp.Text)), &cand); err != nil {
			return nil, err
		}
		if !synthOutputContaminated(cand, lang) {
			parsed = cand
			gotParsed = true
			break
		}
		if attempt == 1 {
			return nil, errors.New("script contamination persisted after retry in profile summary")
		}
	}
	if !gotParsed {
		return nil, errors.New("profile summary synthesis produced no valid clean output")
	}

	out := *base
	out.Sections = append([]Section(nil), base.Sections...)
	ov := cleanLine(parsed.Overview)
	applied := false
	if ov != "" && !norm.HasScriptContamination(ov, lang) {
		out.Overview = clipRunes(ov, 360)
		applied = true
	}
	for i := range out.Sections {
		if len(out.Sections[i].Points) == 0 {
			out.Sections[i].Summary = ""
			continue
		}
		if s := cleanLine(parsed.Sections[string(out.Sections[i].Facet)]); s != "" && !norm.HasScriptContamination(s, lang) {
			out.Sections[i].Summary = clipRunes(s, 280)
			applied = true
		}
	}
	// The recent highlights as the model kept them: only the user's own (it drops what others did). Each kept one is
	// a rewrite of an input item, so it is grounded; an answer without the list keeps the deterministic ones.
	if parsed.Recent != nil {
		var rec []string
		for _, r := range *parsed.Recent {
			if r = cleanLine(r); r != "" && !norm.HasScriptContamination(r, lang) && len(rec) < MaxRecent {
				rec = append(rec, clipRunes(r, 120))
			}
		}
		out.Recent = rec
		applied = true
	}
	if applied {
		out.Mode = ModeModel
	}
	return &out, nil
}

// SectionByFacet returns the section for f, if present.
func (s *Summary) SectionByFacet(f entry.Facet) (Section, bool) {
	if s == nil {
		return Section{}, false
	}
	for _, sec := range s.Sections {
		if sec.Facet == f {
			return sec, true
		}
	}
	return Section{}, false
}
