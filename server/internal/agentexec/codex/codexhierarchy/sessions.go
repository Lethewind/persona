package codexhierarchy

import "github.com/nwverse/persona/server/internal/proto"

// ResolveSessions propagates a sub-Agent's root place through its parent chain.
//
// Public IDs isolate Codex homes. Missing parents remain explicit; cycles
// terminate. When a chain reaches a session that is present, the sub-Agent
// inherits that root's whole space (id, name, kind, index, role and parent), so
// a root in the home space makes every sub-Agent share the home space and a root
// placed elsewhere keeps its own role. A cycle leaves RootSessionID empty.
func ResolveSessions(sessions []proto.Session) {
	byID := make(map[string]int, len(sessions))
	for i, s := range sessions {
		byID[s.SessionID] = i
	}
	for i := range sessions {
		s := &sessions[i]
		if !s.IsSubagent {
			continue
		}
		visited := map[string]bool{s.SessionID: true}
		parent := s.ParentSessionID
		rootIndex := -1
		metadataRoot := s.RootSessionID
		for parent != "" && !visited[parent] {
			visited[parent] = true
			s.RootSessionID = parent
			index, ok := byID[parent]
			if !ok {
				if metadataRoot != "" {
					s.RootSessionID = metadataRoot
					if idx, exists := byID[metadataRoot]; exists {
						rootIndex = idx
					}
				}
				parent = ""
				break
			}
			rootIndex = index
			parent = sessions[index].ParentSessionID
		}
		if parent != "" && visited[parent] {
			s.RootSessionID = ""
		}
		if rootIndex >= 0 {
			// The whole place, so a sub-Agent's space id, name, role and parent always agree (a root in the home
			// space makes its sub-Agents' space the home space too, role included).
			root := sessions[rootIndex]
			s.RepoRoot, s.SpaceID, s.SpaceKind, s.SpaceName, s.SpaceIndex = root.RepoRoot, root.SpaceID, root.SpaceKind, root.SpaceName, root.SpaceIndex
			s.SpaceRole, s.ParentSpaceID = root.SpaceRole, root.ParentSpaceID
		}
	}
}
