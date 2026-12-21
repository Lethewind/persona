// Ownership and trust checks for local adapter configuration files
// (tracking issue #33387, W10-1c3). The final registry file must not be a
// symlink; ancestors (including macOS /var and /tmp aliases), fixed programs
// and fixed script paths may be links, but every link and directory traversed
// must still be locally trusted. These rules are pure over os.FileInfo and the
// injected fixture root; the node root keeps its process and config loading.
package localext

import "os"

// TrustedOwner reports whether info is owned by the current user or root.
// The platform-specific implementation reads the UID from the stat shape.
func TrustedOwner(info os.FileInfo) bool { return trustedOwner(info) }

// TrustedInfo checks ownership and the file type/permission bits for one
// path component. A directory must be a directory; a non-directory must be a
// regular file; executable components must carry an execute bit. Group/other
// writable modes are refused except for a root-owned sticky temporary
// directory, which cannot replace another user's file.
func TrustedInfo(info os.FileInfo, directory, executable bool) bool {
	if !trustedOwner(info) || (directory && !info.IsDir()) || (!directory && !info.Mode().IsRegular()) {
		return false
	}
	if info.Mode().Perm()&0o022 != 0 {
		st := statUID(info)
		// The root-owned sticky temporary directory cannot replace another user's
		// file. Ordinary group- or other-writable directories have no such protection.
		if !directory || st != 0 || info.Mode()&os.ModeSticky == 0 {
			return false
		}
	}
	return !executable || info.Mode().Perm()&0o111 != 0
}
