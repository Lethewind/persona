// Offline transcript scan rules: the time windows, adaptive cache pacing and
// encoded project-directory classification the node uses to decide which
// at-rest transcripts belong in the session list. The node owns the filesystem
// scan and the cache mutex; these functions are the pure decisions behind it.
//
//persona:layer application
package sessionexec

import (
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	// OfflineWindow is how long ordinary workspace transcripts stay listed at rest.
	OfflineWindow = 7 * 24 * time.Hour
	// SpaceOfflineWindow keeps Space-directory transcripts readable longer than
	// ordinary workspace sessions; they are counted in their own bucket.
	SpaceOfflineWindow = 30 * 24 * time.Hour
	// MaxSpaceOffline bounds the separate Space bucket for unkept transcripts.
	MaxSpaceOffline = 100
	// MaxAssistantOffline is how many of the assistant directory's quiet
	// transcripts the list keeps, apart from the newest 80 of every other dir.
	MaxAssistantOffline = 100
)

const (
	// OfflineCacheTTL is how long the offline transcript list is reused normally.
	OfflineCacheTTL = 20 * time.Second
	// OfflineCacheMaxTTL bounds the adaptive extension.
	OfflineCacheMaxTTL = 2 * time.Minute
)

// OfflineRefreshTTL paces full rescans by their measured cost. A short fixed
// TTL lets a scan longer than the TTL be immediately repeated by the next list
// rebuild; reuse the result for at least the scan's own duration (capped) so a
// slow scan cannot chain back-to-back, while keeping the freshness floor.
func OfflineRefreshTTL(lastScan time.Duration) time.Duration {
	ttl := OfflineCacheTTL
	if lastScan > ttl {
		ttl = lastScan
	}
	if ttl > OfflineCacheMaxTTL {
		ttl = OfflineCacheMaxTTL
	}
	return ttl
}

var offlineNonAlnum = lazyre.New(`[^A-Za-z0-9]`)

// ProjectName encodes a directory the way Claude Code names its projects
// folders (every non-alphanumeric run becomes "-").
func ProjectName(dir string) string { return offlineNonAlnum.ReplaceAllString(dir, "-") }

// AssistantProjectName is the encoded projects directory for the node's own
// assistant directory under home.
func AssistantProjectName(home string) string {
	return ProjectName(identity.AssistantDir(home))
}

// AssistantProjectOf maps an encoded projects base back to this node's own
// assistant or Health directory, "" for any other base. The encoding is lossy,
// so only this node's own names map back.
func AssistantProjectOf(home, base string) string {
	own := AssistantProjectName(home)
	switch base {
	case own:
		return identity.AssistantDir(home)
	case strings.TrimSuffix(own, "-assistant") + "-health":
		return identity.HealthDir(home)
	}
	return ""
}

// HealthSpaceProject recognizes current and former Health directory names,
// including a manager's health-m-<hex> directory and a session started below
// one. The Claude project name is lossy, so match its encoded suffixes.
func HealthSpaceProject(base string) bool {
	return strings.HasSuffix(base, "-health") || strings.Contains(base, "-health-m-")
}

// SpaceProjectPossible reports whether an encoded Claude projects directory
// could belong to a Space: a default tracks path, the built-in Health
// directory, or a manager-named track directory (including a subtree).
func SpaceProjectPossible(base string) bool {
	if HealthSpaceProject(base) || strings.Contains(base, "-tracks-") {
		return true
	}
	for dir := range identity.TrackDirs() {
		encoded := ProjectName(dir)
		if base == encoded || strings.HasPrefix(base, encoded+"-") {
			return true
		}
	}
	return false
}

var formerProjectPrefix = sync.OnceValue(func() string {
	return "-" + offlineNonAlnum.ReplaceAllString(compat.StateDir, "-")
})

var meetingProjectMarkers = sync.OnceValue(func() [2]string {
	return [2]string{"--persona-guest-meeting-", formerProjectPrefix() + "-guest-meeting-"}
})

var offlineUUIDRe = lazyre.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// IsMeetingRoomProject reports whether base is the projects folder of a
// meeting room's directory (guest-meeting/<recording id> in the node state
// directory, either spelling).
func IsMeetingRoomProject(base string) bool {
	for _, mark := range meetingProjectMarkers() {
		if i := strings.LastIndex(base, mark); i >= 0 && offlineUUIDRe.MatchString(base[i+len(mark):]) {
			return true
		}
	}
	return false
}

// LauncherCheckProject reports whether base is the encoded projects directory
// of a launcher health check's temporary directory (persona-check-<digits>,
// either the current or the compatibility spelling).
func LauncherCheckProject(base string) bool {
	for _, prefix := range []string{"persona-check-", compat.LauncherCheckDir} {
		i := strings.LastIndex(base, "-"+prefix)
		if i < 0 {
			continue
		}
		digits := base[i+1+len(prefix):]
		if digits != "" && strings.Trim(digits, "0123456789") == "" {
			return true
		}
	}
	return false
}

// LauncherCheckDir reports whether dir is a launcher health check's temp
// directory path.
func LauncherCheckDir(dir string) bool {
	for _, prefix := range []string{"persona-check-", compat.LauncherCheckDir} {
		i := strings.LastIndex(dir, "/"+prefix)
		if i < 0 {
			continue
		}
		digits := dir[i+1+len(prefix):]
		if digits != "" && strings.Trim(digits, "0123456789") == "" {
			return true
		}
	}
	return false
}

// LauncherCheckRun decides whether a transcript is a launcher health check's
// run from its project base, head start directory and whether that start
// directory still exists. The filesystem Stat is the caller's; this is the pure
// classification (the head may not yet name a start directory while the check
// is still running).
func LauncherCheckRun(base, start string, startDirExists bool) bool {
	if !LauncherCheckProject(base) {
		return false
	}
	if startDirExists {
		return false // the directory exists: not one of the check's
	}
	return start == "" || LauncherCheckDir(start)
}
