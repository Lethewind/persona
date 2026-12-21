package assistant

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A closeout is what an agent says of its own work as a turn ends (docs/assistant/agent-work.md "Closeout"): done or
// not, what changed, merged and deployed or not, what was verified, what is missing. The node holds a stop once to
// get one (node/closeout_stop.go) when the manager says so here; the triage reads it before it asks a model.

// closeoutCheck answers a node whose agent is about to stop, after a turn that did work, without a closeout: the
// reason to hold the stop with, or none. Only under the triage's main switch and its closeout switch, and never for
// an assistant conversation or a review's reviewer.
func (s *Service) closeoutCheck(ctx context.Context, machine string, p assistantwire.CloseoutCheckRequest) assistantwire.CloseoutCheckResponse {
	var out assistantwire.CloseoutCheckResponse
	if sw := s.triageSwitches(ctx); !sw.Enabled || !sw.Closeout {
		return out
	}
	if p.SessionID == "" || s.isReviewer(machine, p.SessionID) {
		return out
	}
	if c, ok := s.session(ctx, machine, p.SessionID); ok && c.Assistant {
		return out
	}
	language := answerLanguage(s.hello(ctx).Locale)
	out.Reason = prompts.RenderAgentCloseoutRequired(prompts.AgentCloseoutRequired{
		Form: s.closeoutForm(machine, language), Language: language, PendingApprovalFiles: p.PendingApprovalFiles,
	})
	s.workEvent(machine, p.SessionID, "closeout_asked", nil)
	return out
}

func renderCloseoutRequired(language, form string) string {
	return prompts.RenderAgentCloseoutRequired(prompts.AgentCloseoutRequired{Form: form, Language: language})
}

// closeoutDone is the work state of a turn whose closeout says done: no model is asked. The line is the first thing
// it says it did.
func closeoutDone(c proto.Closeout, artifacts []proto.WorkArtifact, lang i18n.Lang) *proto.WorkState {
	w := &proto.WorkState{Phase: proto.WorkDone, Closeout: &c, Artifacts: workArtifacts(artifacts), By: "rule"}
	if len(c.Did) > 0 {
		w.Line = clip(oneLine(c.Did[0]), 60)
	}
	if w.Line == "" {
		w.Line = i18n.T(lang, "assistant-agents_triage.done")
	}
	return w
}

var (
	closeoutAsksOwner     = closeout.AsksOwner
	closeoutWaitsOnPerson = closeout.WaitsOnPerson
	workArtifacts         = closeout.WorkArtifacts
	closeoutDisproved     = closeout.Disproved
)

// closeoutWork uses the report's status, responsible party and dependency to settle the turn.
func closeoutWork(c proto.Closeout, artifacts []proto.WorkArtifact, lang i18n.Lang) *proto.WorkState {
	disproved := closeoutDisproved(c)
	if !disproved && c.Status == proto.CloseoutDone && !closeoutAsksOwner(c) {
		return closeoutDone(c, artifacts, lang)
	}
	w := &proto.WorkState{Closeout: &c, Artifacts: workArtifacts(artifacts), By: "rule"}
	if disproved {
		return unfinished(w, lang)
	}
	var wait string
	switch {
	case closeoutWaitsOnPerson(c):
		wait = cmpOr(c.Waiting, c.Missing)
	case c.Status == proto.CloseoutBlocked:
		wait = c.Waiting
	}
	if wait == "" {
		return unfinished(w, lang)
	}
	w.Phase, w.Line = proto.WorkBlocked, clip(wait, 60)
	if c.Unblock == unblockUser {
		w.On = proto.WaitUser
		w.Questions = []proto.Question{{Question: wait, Options: []proto.QuestionOption{
			{Label: answerLabel(lang, answerOK)}, {Label: answerLabel(lang, answerSkip)},
		}}}
	} else {
		w.On, w.Wait = proto.WaitExternal, clip(wait, 80)
	}
	return w
}

// checkCloseout looks at the closeout's pull request itself (deploy_check.go: the pull request's merge, and whether
// the running hub contains it) and keeps what it found on c. Nothing when the closeout names no pull request by its
// link, or nothing could be told.
func (s *Service) checkCloseout(ctx context.Context, c *proto.Closeout, artifacts []proto.WorkArtifact) {
	for _, a := range artifacts {
		if a.Kind != "pr" || ciPRURL.FindString(a.Ref) == "" {
			continue
		}
		c.Checked = closeoutChecked(s.checkPRDeployment(ctx, a.Ref, true))
		return
	}
}

func closeoutChecked(r deployResult) *proto.CloseoutChecked {
	switch r.State {
	case deployIn:
		checked := &proto.CloseoutChecked{Deployed: proto.CloseoutYes, LocalDeployment: r.Receipt.byHead && !strings.EqualFold(r.Receipt.sha, r.Merge)}
		if r.Merge != "" {
			checked.Merged = proto.CloseoutYes
		} else if r.NotMerged {
			checked.Merged = proto.CloseoutNo
		}
		return checked
	case deployOut:
		return &proto.CloseoutChecked{Merged: proto.CloseoutYes, Deployed: proto.CloseoutNo}
	case deployUnmerged:
		return &proto.CloseoutChecked{Merged: proto.CloseoutNo, Deployed: proto.CloseoutNo}
	case deployNotIn:
		checked := &proto.CloseoutChecked{Deployed: proto.CloseoutNo}
		if r.Merge != "" {
			checked.Merged = proto.CloseoutYes
		}
		return checked
	}
	if r.Merge != "" {
		return &proto.CloseoutChecked{Merged: proto.CloseoutYes} // upstream merge was found, deployment could not be checked
	}
	return nil
}
