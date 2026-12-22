package store

import (
	"os"
	"path/filepath"
)

// ClaimsWrittenMarkerFile is a zero-byte marker placed in the state directory
// the first time a claims-aware binary commits at least one entry carrying
// Entry.Claims to state.json. Older pre-claims binaries ignore and leave this
// file untouched across rollbacks, allowing startup recovery to distinguish a
// post-rollback state (marker present, hot Claims stripped) from an upgraded
// legacy state that has never written Claims (marker absent, zero I/O).
const ClaimsWrittenMarkerFile = "claims-written.marker"

// TouchClaimsWrittenMarker creates ClaimsWrittenMarkerFile in dir if absent.
func TouchClaimsWrittenMarker(dir string) error {
	if dir == "" {
		return nil
	}
	path := filepath.Join(dir, ClaimsWrittenMarkerFile)
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

// HasClaimsWrittenMarker reports whether ClaimsWrittenMarkerFile exists in dir.
func HasClaimsWrittenMarker(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, ClaimsWrittenMarkerFile))
	return err == nil
}

func (s *Store) ensureClaimsWrittenMarkerLocked() {
	if s == nil || s.Dir == "" || s.S == nil || s.claimsMarkerWritten {
		return
	}
	hasClaims := false
	for _, e := range s.S.Entries {
		if e != nil && e.Claims != nil {
			hasClaims = true
			break
		}
	}
	if !hasClaims {
		return
	}
	if err := TouchClaimsWrittenMarker(s.Dir); err == nil {
		s.claimsMarkerWritten = true
	}
}
