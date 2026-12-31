package assist

import (
	"sort"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/i18n"
)

// triageStatus is how triage stands for the apps (GET /api/v1/inbox triage): the new items held back by the last
// collection of each source, because the model could not sort them and they have no fallback tier, or because the
// round had more than it sorts. "ok" when none wait.
type triageStatus struct {
	State   string         `json:"state"`            // ok | unconfigured | paused | error | timeout | behind
	Reason  string         `json:"reason,omitempty"` // the state for people: "model out of quota"
	Waiting int            `json:"waiting"`
	Sources []triageSource `json:"sources,omitempty"`
}

// TriageStatus names the status shape outside this package without adding an exported-field record of this package.
type TriageStatus = triageStatus

// triageSource is one source's share.
type triageSource struct {
	Source  string `json:"source"`
	Name    string `json:"name,omitempty"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Waiting int    `json:"waiting"`
	// ReadError: the last round could not read the source (assistantwire.ReadTimeout / ReadRateLimited /
	// ReadFailed), so what it lists may be behind; ReadReason says so for people. Absent when it was read.
	ReadError  string `json:"read_error,omitempty"`
	ReadReason string `json:"read_reason,omitempty"`
}

// TriageSource names one source's share outside this package.
type TriageSource = triageSource

// TriageStatus builds the current triage status, including the sources whose last collection could not be read and
// the mail accounts behind their own source ids.
func (s *Sorter) TriageStatus(l i18n.Lang) TriageStatus {
	out := triageStatus{State: "ok"}
	at := map[string]int{}
	for src, x := range s.Held() {
		out.Waiting += x.Waiting()
		at[src] = len(out.Sources)
		out.Sources = append(out.Sources, triageSource{Source: src, Name: x.Name(), State: x.State(), Reason: x.Reason(), Waiting: x.Waiting()})
		if out.State == "ok" || MoreTelling(x.State(), out.State) {
			out.State, out.Reason = x.State(), x.Reason()
		}
	}
	readErrs, mailErrs := s.desk.ReadErrors()
	if len(readErrs) > 0 {
		for src, code := range readErrs {
			i, ok := at[src]
			if !ok {
				i = len(out.Sources)
				out.Sources = append(out.Sources, triageSource{Source: src, Name: s.desk.Said(src), State: "ok"})
			}
			code = inboxcontext.KnownReadError(code)
			out.Sources[i].ReadError, out.Sources[i].ReadReason = code, i18n.T(l, "assistant-inbox_admit.read_"+code)
		}
	}
	// A mail account is a source of its own here, "mail:<account>" (as a source that moves between managers is
	// named), so the apps name the one behind by its address.
	for id, f := range mailErrs {
		code := inboxcontext.KnownReadError(f.ReadError)
		out.Sources = append(out.Sources, triageSource{Source: "mail:" + id, Name: f.Email, State: "ok", ReadError: code,
			ReadReason: i18n.T(l, inboxcontext.MailReadReasonKey(code))})
	}
	sort.Slice(out.Sources, func(i, j int) bool { return out.Sources[i].Source < out.Sources[j].Source })
	return out
}
