//go:build windows

package localext

import "os"

// Windows ownership is checked by the ACL layer in the node root's platform
// adapter; the portable permission rule has no UID stat shape here.
func trustedOwner(os.FileInfo) bool { return true }

func statUID(os.FileInfo) uint32 { return 0 }
