package node

import (
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/transcript"
)

// automaticCompact is pending until a boundary after AfterSeq is observed. Boundaries
// keep their exact ID so later manual commands and historical pages remain truthful.
// The node-free record and projection rules live in sessionexec/assistant; this alias
// keeps sessionState and the white-box tests on the root type.
type automaticCompact = assistant.AutomaticCompact

func newAutomaticCompact(afterSeq int, history string) automaticCompact {
	return assistant.NewAutomaticCompact(afterSeq, history)
}

func (n *Node) beginAutomaticCompact(id string) {
	if n.state == nil {
		return
	}
	f, err := n.file(id)
	if err != nil {
		return // No transcript evidence: keep the runtime's own attribution.
	}
	if err := n.refresh(id, f); err != nil {
		return
	}
	end := f.End()
	n.state.update(id, func(st *sessionState) bool {
		st.AutomaticCompacts = append(slices.Clone(st.AutomaticCompacts), newAutomaticCompact(end.To, end.History))
		return true
	})
}

func (n *Node) finishAutomaticCompact(id string, success bool) {
	if n.state == nil {
		return
	}
	st, _ := n.state.get(id)
	if !assistant.PendingAutomaticCompacts(st.AutomaticCompacts) {
		return
	}
	if success {
		if f, err := n.file(id); err == nil {
			// The boundary may have reached stdout before the file watcher read it.
			_ = n.refresh(id, f)
			n.automaticCompactItems(id, f, nil)
		}
	}
	n.state.update(id, func(st *sessionState) bool {
		// A failed/interrupted request must never claim a later manual boundary.
		st.AutomaticCompacts = assistant.DropPendingAutomaticCompacts(st.AutomaticCompacts)
		return true
	})
}

// automaticCompactItems projects the existing auto trigger for every transcript
// reader (pushes, pages and individual items), reusing all clients' localized labels.
func (n *Node) automaticCompactItems(id string, f *transcript.File, items []proto.Item) []proto.Item {
	if n.state == nil || f == nil {
		return items
	}
	history := f.End().History
	st, _ := n.state.get(id)
	for _, r := range st.AutomaticCompacts {
		if r.Boundary != "" || r.History != history {
			continue
		}
		after := r.AfterSeq
		for {
			page, more, _ := f.After(after, 2000)
			boundary := ""
			for _, it := range page {
				after = max(after, it.Seq)
				if it.Compact != nil || (it.Role == "system" && it.Kind == proto.KindNotice && it.Text == transcript.CompactedNotice) {
					boundary = it.ID
					break
				}
			}
			if boundary != "" {
				n.state.update(id, func(st *sessionState) bool {
					next, changed := assistant.BindAutomaticCompactBoundary(st.AutomaticCompacts, r.AfterSeq, history, boundary)
					if !changed {
						return false
					}
					st.AutomaticCompacts = next
					return true
				})
				break
			}
			if !more || len(page) == 0 {
				break
			}
		}
	}
	st, _ = n.state.get(id)
	return assistant.TagAutomaticCompactItems(items, st.AutomaticCompacts, history)
}
