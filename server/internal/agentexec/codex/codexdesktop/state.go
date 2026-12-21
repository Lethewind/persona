package codexdesktop

import (
	"slices"

	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// AppStateBuild is the pure merge of the App's legacy sidebar state with its
// native project catalog and thread assignments. The node package owns the
// cache and the live AppStateView type; this is the node-free assembly.
type AppStateBuild struct {
	unread      map[string]bool
	projectless map[string]bool
	assigned    map[string]string // thread → project id
	sidebar     []string
}

// Unread returns the unread thread set.
func (b AppStateBuild) Unread() map[string]bool { return b.unread }

// Projectless returns the threads kept outside every project.
func (b AppStateBuild) Projectless() map[string]bool { return b.projectless }

// Assigned returns thread → canonical project id.
func (b AppStateBuild) Assigned() map[string]string { return b.assigned }

// Sidebar returns the valid sidebar thread ids, sorted and compacted.
func (b AppStateBuild) Sidebar() []string { return b.sidebar }

// appStateInput is the node-free projection inputs for mergeAppState.
type appStateInput struct {
	Unread            []string
	Projectless       []string
	LegacyAssignments map[string]string // thread → project id from global state
	ThreadProjects    map[string]string // thread → canonical project id; "" = confirmed projectless
	NativeProjectIDs  map[string]string // native project id → canonical project id
}

// BuildAppState merges one project snapshot into the sidebar maps and ordered
// id list. The node package owns the cache and the live AppStateView type; this
// is the node-free assembly.
func BuildAppState(snapshot appdb.Snapshot, maxSidebar int) AppStateBuild {
	return mergeAppState(appStateInput{
		Unread:            snapshot.Unread(),
		Projectless:       snapshot.Projectless(),
		LegacyAssignments: snapshot.LegacyAssignments(),
		ThreadProjects:    snapshot.ThreadProjects(),
		NativeProjectIDs:  snapshot.NativeProjectIDs(),
	}, maxSidebar)
}

// mergeAppState is the pure merge of the App's legacy sidebar state with its
// native project catalog and thread assignments. maxSidebar bounds the list;
// invalid session ids are dropped.
func mergeAppState(in appStateInput, maxSidebar int) AppStateBuild {
	b := AppStateBuild{
		unread:      map[string]bool{},
		projectless: map[string]bool{},
		assigned:    map[string]string{},
	}
	for _, id := range in.Unread {
		b.unread[id] = true
	}
	for _, id := range in.Projectless {
		b.projectless[id] = true
	}
	for id, pid := range in.LegacyAssignments {
		if canonical := in.NativeProjectIDs[pid]; canonical != "" {
			pid = canonical
		}
		b.assigned[id] = pid
	}
	for id, pid := range in.ThreadProjects {
		if pid == "" {
			delete(b.assigned, id)
			b.projectless[id] = true
			continue
		}
		b.assigned[id] = pid
		delete(b.projectless, id)
	}
	add := func(id string) {
		if nodeclient.ValidSessionID(id) && len(b.sidebar) < maxSidebar {
			b.sidebar = append(b.sidebar, id)
		}
	}
	for id := range b.projectless {
		add(id)
	}
	for id := range b.assigned {
		add(id)
	}
	slices.Sort(b.sidebar)
	b.sidebar = slices.Compact(b.sidebar)
	return b
}
