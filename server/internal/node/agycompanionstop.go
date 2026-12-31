package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

// resolveAgyCompanionStop authorizes session.stop's handling of the Antigravity companion row id
// agy-<conversation-uuid>, which is not a terminal row id itself. A to-do keeps the id an Agent was
// quoted or addressed by, so after a companion restart a continues takeover asks session.stop for that
// exact id. The plain "invalid session id" answer the generic guard gives for it is not authoritative:
// a live pane normally runs the conversation under its pane-derived row, and when two panes report the
// same conversation the session list omits the companion alias from both rows (nameAgyAliases).
//
// The decision is therefore made from the node's own raw per-pane attribution (PaneBook.AgyReported),
// which keeps two panes reporting one conversation as two attributions instead of suppressing the
// alias. It returns:
//
//   - stopID unchanged for every id that is not the agy companion shape;
//   - the unique attributing pane's row id, so the ordinary stoppable/quitAgent path stops it;
//   - a codeNotFound refusal when no pane/fresh hook remains and no active runtime ownership, start or
//     held presence lock belongs to the conversation: the authoritative orphaned answer the hub releases on;
//   - another refusal (never not_found) for every uncertain or live case: several panes attribute it,
//     an unplaced raw pane or a just-reported hook names it, an active runtime/assistant owns the id, a
//     start is in flight, or an unseen terminal may hold its presence lock. Those stay fail-closed in the hub.
func (n *Node) resolveAgyCompanionStop(id string, retire bool) (stopID string, err error) {
	verdict := agy.CompanionStopResolve(n.agyCompanionStopDeps(), id, retire)
	if verdict.Refuse {
		return "", refusal(verdict.Code, verdict.Message, nil)
	}
	return verdict.StopID, nil
}

// agyCompanionStopRecheck closes the window between resolveAgyCompanionStopAttribution and actually
// quitting the routed row. The routed row MUST still be the unique attribution of conversation: if a
// refresh moved that same pane/row to another conversation (the pane-derived row id stays identical), the
// attribution for conversation becomes empty and a loose check would let the Ctrl+C reach the new
// conversation. Any ambiguity, fresh hook, missing attribution or another row therefore refuses hard;
// only rowID == routedRow is allowed. A pane that exited in this window takes one fail-closed retry,
// which then resolves to authoritative not_found.
func (n *Node) agyCompanionStopRecheck(conversation, routedRow string) error {
	verdict := agy.CompanionStopRecheck(n.agyCompanionStopDeps(), conversation, routedRow)
	if verdict.Refuse {
		return refusal(verdict.Code, verdict.Message, nil)
	}
	return nil
}

// agyCompanionStopPostQuit verifies after a successful Ctrl+C quit that NOTHING still attributes the
// conversation: a twin that appeared during quit verification, or a refresh interleaving that leaves a
// raw claim for the just-quit pane, would survive quitAgent's routed-row-only disappearance check. Any
// remaining claim is therefore a hard refusal, as is a presence lock still held by another terminal.
func (n *Node) agyCompanionStopPostQuit(conversation string) error {
	verdict := agy.CompanionStopPostQuit(n.agyCompanionStopDeps(), conversation)
	if verdict.Refuse {
		return refusal(verdict.Code, verdict.Message, nil)
	}
	return nil
}

// agyCompanionStopIfAnyLive covers the stoppable !ok path: the routed row is already absent, so ANY
// remaining pane attribution (even a raw-only one a mixed refresh published) or a held/unknown presence
// lock means the conversation may still be live. It must not be answered as idempotent stopped=false.
func (n *Node) agyCompanionStopIfAnyLive(conversation string) error {
	verdict := agy.CompanionStopIfAnyLive(n.agyCompanionStopDeps(), conversation)
	if verdict.Refuse {
		return refusal(verdict.Code, verdict.Message, nil)
	}
	return nil
}

// agyStopAbsentVerdict is stopWithCause's decision when stoppable reports the resolved row not running.
// For a companion uuid that resolved to a pane row, a refresh may have moved the conversation elsewhere,
// so re-check raw attribution; every other id keeps the old idempotent (false,nil) answer.
func (n *Node) agyStopAbsentVerdict(origID, resolvedID string) error {
	verdict := agy.CompanionStopAbsentVerdict(n.agyCompanionStopDeps(), origID, resolvedID)
	if verdict.Refuse {
		return refusal(verdict.Code, verdict.Message, nil)
	}
	return nil
}

// agyCompanionPresenceVeto refuses not_found/success when the conversation's presence lock is held or its
// state cannot be read: an untracked terminal may still run it. Missing/free are the only clear states.
func (n *Node) agyCompanionPresenceVeto(conversation string) error {
	verdict := agy.CompanionPresenceVeto(n.agyCompanionStopDeps(), conversation)
	if verdict.Refuse {
		return refusal(verdict.Code, verdict.Message, nil)
	}
	return nil
}

// agyRuntimeRowActive reports whether a runtime's own row is still doing Agent work. An explicit at-rest
// status is not active; an empty/unknown status stays conservative (active) so ownership is not dropped.
func agyRuntimeRowActive(row proto.Session) bool {
	return agy.CompanionRuntimeRowActive(row)
}

// agyCompanionAttribution summarizes which local panes raw-report one Antigravity conversation.
type agyCompanionAttribution struct {
	ambiguous bool // more than one pane attributes it, an attributing raw pane has no stoppable row,
	// or a transcript needed to rule out a subagent of the conversation could not be read
	freshHook bool // a hook report within AgyReportGrace names it for a pane no row attributes now
}

// agyCompanionStopAttribution returns the single stoppable live-row id when exactly one placed pane
// attributes conversation; see agyCompanionAttributedPanes for the scan.
func (n *Node) agyCompanionStopAttribution(conversation string) (rowID string, got agyCompanionAttribution) {
	id, attribution := agy.CompanionStopAttribution(n.agyCompanionStopDeps(), conversation)
	return id, agyCompanionAttribution{ambiguous: attribution.Ambiguous, freshHook: attribution.FreshHook}
}

// agyCompanionAttributedPanes is the raw per-pane scan: it maps every pane attributing conversation to
// its live-row id ("" when only a raw snapshot names the pane). Unlike
// agyConversation/rawAgyConversationLocked it does not suppress a report because a second pane gives the
// same conversation: that duplication is exactly the alias-omission case the stop decision stays hard on.
// A raw id can also be a built-in subagent of conversation (#13336), so the sender parent chain is
// resolved here as agyConversation does, without its cross-pane suppression.
func (n *Node) agyCompanionAttributedPanes(conversation string) (attributed map[string]string, got agyCompanionAttribution) {
	panes, attribution := agy.CompanionAttributedPanes(n.agyCompanionStopDeps(), conversation)
	return panes, agyCompanionAttribution{ambiguous: attribution.Ambiguous, freshHook: attribution.FreshHook}
}

// agyCompanionStopDeps binds the pane book and the runtime helpers the
// attribution/stop engine reads. The node keeps every field and global; the
// library only runs the decision sequence.
func (n *Node) agyCompanionStopDeps() agy.CompanionStopDeps {
	return agy.CompanionStopDeps{
		Now:         time.Now,
		ReportGrace: panes.AgyReportGrace,
		Look: func(conv string) (rows []agy.CompanionAgentRow, reports []agy.CompanionHookReport) {
			v := n.panes.View()
			for id, a := range v.Agents() {
				if a.PaneID == "" {
					continue
				}
				bound, reported := "", v.AgyReported(panebind.PaneRow(a))
				if b := v.AgyBound(a.PaneID); b.Verified() && !v.AgyCleared(a.PaneID, b.Conversation()) {
					bound = b.Conversation()
				}
				rows = append(rows, agy.CompanionAgentRow{
					RowID:         id,
					PaneID:        a.PaneID,
					Herdr:         reported.Herdr(),
					Hook:          reported.Hook(),
					Bound:         bound,
					BoundVerified: bound != "",
					Cleared:       v.AgyCleared(a.PaneID, conv),
				})
			}
			for a := range v.HostAgents() {
				if a.PaneID == "" {
					continue
				}
				reported := v.AgyReported(panebind.PaneRow(a))
				rows = append(rows, agy.CompanionAgentRow{
					PaneID:  a.PaneID,
					Herdr:   reported.Herdr(),
					Hook:    reported.Hook(),
					Cleared: v.AgyCleared(a.PaneID, conv),
				})
			}
			for pane, rep := range v.AgyReports() {
				reports = append(reports, agy.CompanionHookReport{
					Pane:         pane,
					Conversation: v.AgyReported(panes.NewAgyRow(pane, "")).Hook(),
					At:           rep.At(),
				})
			}
			return rows, reports
		},
		RootFor: n.agyRootFor,
		ProbeConversation: func(dir, id string) panebind.TranscriptKind {
			return n.agyBindEnv(n.agyRootFor).ProbeConversation(dir, id)
		},
		ResolveSubagentParent: func(dir, id string) string {
			return n.agyBindEnv(n.agyRootFor).ResolveSubagentParent(dir, id)
		},
		ConversationID: agyConversationID,
		PresenceProbe:  func(path string) panebind.LockState { return agyPresenceLockProbe(path) },

		IsAssistantSession: n.isAssistantSession,
		RuntimeAssistant:   n.runtimeAssistant,
		ExternalCodex:      n.externalCodex,
		RuntimeBelongs: func(id string) bool {
			h, _, known := n.runtimes.belongs(id)
			return h != nil || known
		},
		RuntimeRow: func(id string) (proto.Session, bool) {
			row, _, ok := n.runtimes.rowOf(id)
			return row, ok
		},
		Restarting: n.switching().UnderWay,
		StartEnded: func(id string) (time.Time, bool) {
			r := n.starts.get(id)
			if r == nil {
				return time.Time{}, false
			}
			return r.ended, true
		},

		CodeAgyInTerminal: codeAgyInTerminal,
		CodeNotFound:      codeNotFound,
		NoTerminal:        noTerminal,
		NotRetirable:      notRetirable,
	}
}
