package desktop

import "github.com/nwverse/persona/server/internal/proto"

// Listing is what one read of the index says of a session list: which rows
// belong under others, where they were started and which are archived. It is
// never changed in place. The zero value knows no session of the app.
type Listing struct {
	parents, origins map[string]string
	earlier          map[string][]ClaudeDesktopNow
	before           map[string][]string
	archived         map[string]bool
}

// Listing is the index's part in a session list.
func (x ClaudeDesktopIndex) Listing() Listing {
	archived := map[string]bool{}
	for id, visible := range x.Visible {
		if !visible {
			archived[id] = true
		}
	}
	for id := range x.Earlier {
		if _, has := x.Visible[id]; !has && wentOn(x.Earlier[id], nil) {
			archived[id] = true
		}
	}
	return Listing{parents: x.Parents, origins: x.Origins, earlier: x.Earlier, before: x.Before, archived: archived}
}

// Fold has the transcripts a session went on from fold into its current row
// (#14394), but for the ones keep names.
func (l Listing) Fold(list []proto.Session, keep func() map[string]bool) []proto.Session {
	if len(l.earlier) == 0 {
		return list
	}
	return FoldEarlier(list, l.earlier, l.before, keep())
}

// LinkSides puts side sessions under the sessions that started them (#5935).
func (l Listing) LinkSides(list []proto.Session) { linkSideSessions(list, l.parents) }

// Place puts the sessions in the projects of the folders they were started in
// (#8521), resolving a folder with resolve.
func (l Listing) Place(list []proto.Session, home string, resolve func(string) string) {
	placeClaudeDesktop(list, l.origins, home, resolve)
}

// Archived reports whether every entry of transcript id is archived.
func (l Listing) Archived(id string) bool { return l.archived[id] }
