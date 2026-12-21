package runtimereg

import "github.com/nwverse/persona/server/internal/proto"

// LiveSessionRow reports whether a runtime session row is an active,
// non-archived conversation.
func LiveSessionRow(s proto.Session) bool {
	return s.SessionID != "" && !s.Archived && !s.IsDeleted() && s.Status != proto.StatusOffline
}

// StartedHere reports whether a row is a session the runtime has, not one it
// lists only while starting or after that start failed.
func StartedHere(s proto.Session) bool {
	return !s.Starting && s.StartError == ""
}
