package models

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

type acceptanceLines struct {
	Changed string `json:"changed"`
	Link    string `json:"link"`
	How     string `json:"how"`
}

// JudgeAcceptance only accepts a link present in the original input.
func (s *Component) JudgeAcceptance(ctx context.Context, in prompts.Acceptance) (changed, link, how string, err error) {
	ctx, j := s.BeginJudge(ctx, "acceptance", "first")
	var out acceptanceLines
	if err := j.Model().JSON(ctx, prompts.RenderAcceptance(), prompts.RenderAcceptanceInput(in), &out); err != nil {
		j.Finish(err, "fallback", false)
		return "", "", "", err
	}
	out.Changed = textfmt.Clip(textfmt.OneLine(out.Changed), 60)
	out.How = textfmt.Clip(textfmt.OneLine(out.How), 120)
	out.Link = strings.TrimSpace(out.Link)
	rejected := out.Link != "" && !slices.Contains(in.Links, out.Link)
	if rejected {
		out.Link = ""
	}
	j.Finish(nil, "judged", rejected)
	return out.Changed, out.Link, out.How, nil
}
