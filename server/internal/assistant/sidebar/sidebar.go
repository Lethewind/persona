// Package sidebar projects the Persona chats shown in every client's sidebar.
//
//persona:layer library
package sidebar

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Append keeps the assistant view's scope and deletion rules, including archived history when requested.
func Append(out []proto.Session, rows []proto.Session, machine, space string, withArchived bool, rowSpace func(proto.Session) (string, bool)) []proto.Session {
	if len(out) == 0 && len(rows) > 0 {
		out = make([]proto.Session, 0, len(rows))
	}
	for _, c := range rows {
		if !c.Assistant || c.IsDeleted() || c.IsAgentIntroduced() || (!withArchived && c.Archived) {
			continue
		}
		sp, known := rowSpace(c)
		if !known || sp != space {
			continue
		}
		c.MachineID, c.Space = cmp.Or(c.MachineID, machine), sp
		out = append(out, c)
	}
	return out
}

// Count counts each available Persona chat once, including the main chat but not side chats or spaces.
// Rows have already been scoped and deduplicated by the manager's assistant view.
func Count(rows []proto.Session, manager string) assistantwire.Sidebar {
	seen := make(map[string]bool, len(rows))
	for _, c := range rows {
		if c.Assistant && !c.Archived && !c.IsDeleted() && !c.IsAgentIntroduced() && !c.IsListedInAgents() && c.Space == "" && c.Origin != "aside" && (c.Manager == "" || c.Manager == manager) {
			seen[c.SessionID] = true
		}
	}
	return assistantwire.Sidebar{UnarchivedChatCount: len(seen)}
}

// CountPtr supplies the optional snapshot field without omitting an explicit zero.
func CountPtr(rows []proto.Session, manager string) *assistantwire.Sidebar {
	count := Count(rows, manager)
	return &count
}
