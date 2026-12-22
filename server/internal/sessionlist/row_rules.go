package sessionlist

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionorigin"
)

// SpaceSession reports whether s runs in a space, by its own Space or its directory. The hub cannot see the
// manager's registry of spaces, so any space hides; this is the same rule the hub root's spaceSession applied.
func SpaceSession(s *proto.Session) bool { return SpaceRow(s.Space, s.Cwd) }

// SpaceRow is SpaceSession of a row's own Space and its directory.
func SpaceRow(space, cwd string) bool {
	return space != "" || identity.InSpace(cwd)
}

// IndexedRow is row's item in the paged index (row stamped with manager when stamp), folded under (rootMachine, root)
// ("" for none; empty rootMachine means mid, Fold.Root / RootMachine), raw its encoding and indexed what the index
// holds under id (the zero Item for none). When indexed's Full is raw with the same pane_source, its Summary is what
// row's is too: the summary is cut from the fields raw encodes. Both are then kept, and the item is unchanged for
// Replace, rather than marshalled again. The scalars are always read from row.
func IndexedRow(mid, id string, row *proto.Session, stamp bool, manager, root, rootMachine string, localKids proto.SessionChildren, raw json.RawMessage, indexed Item) Item {
	project := row.RepoRoot
	if project == "" {
		project = row.WorkspaceCwd
	}
	if project == "" {
		project = row.Cwd
	}
	group := row.SpaceID
	if group == "" {
		group = row.WorkspaceID
	}
	pane := sessionorigin.Of(*row)
	// the open to-do it is on: the manager sets row.Todo for an active link only (a done one is completed_todo)
	todo := ""
	if row.Todo != nil {
		todo = row.Todo.ID
	}
	item := Item{
		ID: id, Machine: mid, Project: project, Group: group, PaneSource: pane, HiddenByDirectory: row.HiddenByDirectory(),
		State: row.State, BackgroundWaiting: row.BackgroundWaiting, JustFinished: row.Work != nil && row.Work.JustFinished,
		Source: row.SourceKind, Provider: row.Agent, UpdatedAt: row.UpdatedAt,
		Fold: IndexedFold(mid, row, root, rootMachine, todo, localKids, indexed.Fold), Private: SpaceSession(row), Assistant: row.Assistant,
		Subagent: row.IsSubagent || row.IsCodexSubagent(), AgentIntroduced: row.IsAgentIntroduced(),
	}
	// What q finds a row by: the fields the apps' own searches read, the branch too (#4770).
	text := [...]string{row.Title, row.Cwd, row.RepoRoot, row.Branch, row.SpaceName, row.SlotName, row.AgentName, row.LastText}
	if was, ok := indexed.Full.(json.RawMessage); ok && SameIndexedFull(was, raw, pane) {
		item.Summary, item.Full = indexed.Summary, indexed.Full
		if indexed.Fold != nil && indexed.Fold.UnreadDisplay != nil {
			item.Fold = WithUnreadDisplay(item, indexed.Fold.UnreadDisplay, indexed.Fold)
		}
		if item.SearchText = indexed.SearchText; !JoinedBy(item.SearchText, text[:], '\n') {
			item.SearchText = strings.Join(text[:], "\n")
		}
		return item
	}
	cut := RuntimeSummary(*row)
	if stamp {
		cut.Manager = manager // what RuntimeSummary copies from a stamped row; nothing else of it reads the manager
	}
	summary, _ := json.Marshal(cut)
	item.Summary = json.RawMessage(summary)
	// Reuse the exact legacy encoding, including compatibility keys.
	extra := struct {
		PaneSource string `json:"pane_source"`
	}{pane}
	item.Full = ListFields(raw, extra)
	// Only non-assistant list display copies receive the legacy agent_introduced
	// override so Assistant conversation views never see synthetic agent_introduced=true.
	// Paged filtering and counts still fold projected Assistant rows via Fold.BackgroundUnreadSet.
	if row.State == proto.StateUnread && !row.Assistant && !row.IsSubagent && row.Hierarchy != nil &&
		row.Hierarchy.BackgroundUnread != proto.BoolUnset && row.BackgroundUnread() != item.AgentIntroduced {
		cp := *row
		cp.Manager = cut.Manager
		cp.SetAgentIntroduced(row.BackgroundUnread())
		cut.Session.SetAgentIntroduced(row.BackgroundUnread())
		full, err := json.Marshal(cp)
		summary, summaryErr := json.Marshal(cut)
		if err == nil && summaryErr == nil {
			item.Fold = WithUnreadDisplay(item, NewUnreadDisplay(ListFields(full, extra), summary), nil)
		}
	}
	item.SearchText = strings.Join(text[:], "\n")
	return item
}

// WithUnreadDisplay returns item's fold carrying display, preserving was when the resulting fold is unchanged. A
// change of fold need not re-encode an unchanged display row. Never overwrite the previous fold, which a cursor can
// still be reading.
func WithUnreadDisplay(item Item, display *UnreadDisplay, was *Fold) *Fold {
	fold := Fold{State: item.State, BackgroundWaiting: item.BackgroundWaiting}
	if item.Fold != nil {
		fold = *item.Fold
	}
	fold.UnreadDisplay = display
	if was != nil && fold == *was {
		return was
	}
	kept := fold
	return &kept
}

// FoldedStateWith is the state a parent shows when its children roll up: needs_you wins, then working, then
// unread sides; otherwise the parent's own state.
func FoldedStateWith(s *proto.Session, c proto.SessionChildren) string {
	switch {
	case s.State == proto.StateNeedsYou || c.NeedsYou > 0:
		return proto.StateNeedsYou
	case c.Working > 0 && s.State != proto.StateUnread && !(s.State == proto.StateIdle && s.AwaitsReply):
		return proto.StateWorking
	case c.SidesUnread > 0 && s.State != proto.StateWorking:
		return proto.StateUnread
	}
	return s.State
}

// IndexedFold is machine mid's row's optional Fold: its fold under (rootMachine, root) and open to-do, nil when it
// has neither and shows its own state and background wait (a row without children or a to-do), else was when that
// is the same metadata, else a new one. A side session folded under root is searched as root's row (SearchAs, #7944).
// Folds are shared between copies of an item and never written in place.
func IndexedFold(mid string, row *proto.Session, root, rootMachine, todo string, localKids proto.SessionChildren, was *Fold) *Fold {
	if root == "" {
		rootMachine = ""
	}
	kids := row.Children()
	fold := Fold{
		Root: root, RootMachine: rootMachine, State: row.FoldedState(), Todo: todo,
		BackgroundUnread:    row.BackgroundUnread(),
		BackgroundUnreadSet: row.State == proto.StateUnread && row.Hierarchy != nil && row.Hierarchy.BackgroundUnread != proto.BoolUnset,
		ListedInAgents:      row.IsListedInAgents(),
		BackgroundWaiting:   row.BackgroundWaiting && kids.Working == 0 && kids.NeedsYou == 0,
	}
	if kids.Total > 0 && localKids.Total < kids.Total {
		// Parent rolls up at least one cross-machine child. Legacy roots=1 clients (without
		// cross_machine_hierarchy=1) keep cross-machine children listed separately, so compute
		// the parent's same-machine-only folded state to avoid double-counting needs_you/working.
		fold.HasLegacyFold = true
		fold.LegacyState = FoldedStateWith(row, localKids)
		fold.LegacyBackgroundWaiting = row.BackgroundWaiting && localKids.Working == 0 && localKids.NeedsYou == 0
	}
	if root == "" && (row.IsSubagent || row.IsCodexSubagent()) {
		directParent := row.ParentSessionID
		if directParent == "" {
			directParent = row.AskingParentSessionID()
		}
		if directParent == "" && row.RootSessionID != "" && row.RootSessionID != row.SessionID {
			directParent = row.RootSessionID
		}
		if directParent != "" {
			fold.DirectParent = directParent
			if pm := row.ParentMachineID(); pm != "" && pm != mid {
				fold.DirectParentMachine = pm
			}
		}
	}
	if root != "" && rootMachine == "" && row.FoldedAs() == proto.FoldedAsSide {
		fold.SearchAs, fold.SearchSession = ListID(mid, root), row.SessionID
	}
	switch {
	case fold == (Fold{State: row.State, BackgroundWaiting: row.BackgroundWaiting}):
		return nil
	case was != nil && *was == fold:
		return was
	}
	kept := fold // only a new fold goes to the heap: &fold would put every row's there
	return &kept
}

// paneSourceKey is what ListFields puts between a row's fields and its pane_source value.
const paneSourceKey = `,"pane_source":"`

// SameIndexedFull reports whether indexed is ListFields(raw, pane_source) byte for byte, without building it.
// A pane source JSON would escape is never taken as the same.
func SameIndexedFull(indexed, raw []byte, pane string) bool {
	head := raw[:len(raw)-1]
	if len(indexed) != len(head)+len(paneSourceKey)+len(pane)+2 || !plainJSONString(pane) {
		return false
	}
	tail := indexed[len(head):]
	return string(tail[len(paneSourceKey):len(tail)-2]) == pane && string(tail[len(tail)-2:]) == `"}` &&
		string(tail[:len(paneSourceKey)]) == paneSourceKey && bytes.Equal(indexed[:len(head)], head)
}

// JoinedBy reports whether s is strings.Join(parts, string(sep)), without joining them.
func JoinedBy(s string, parts []string, sep byte) bool {
	for i, p := range parts {
		if i > 0 {
			if s == "" || s[0] != sep {
				return false
			}
			s = s[1:]
		}
		if !strings.HasPrefix(s, p) {
			return false
		}
		s = s[len(p):]
	}
	return s == ""
}
