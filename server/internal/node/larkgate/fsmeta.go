package larkgate

import "time"

// FileOwner is the uid/gid and timestamps only the system stat keeps. It is
// shared by every platform; the platform-specific fileInfoSys fills it.
type FileOwner struct {
	UID, GID   int
	OK         bool
	Ctime      time.Time
	Birth      time.Time
	BirthKnown bool
}
