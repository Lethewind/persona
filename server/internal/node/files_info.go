package node

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/machineops/local/fileinfo"
	"github.com/nwverse/persona/server/internal/node/larkgate"
)

// The file page's Info sheet (#5827, docs/protocol/protocol.md "File details and links"): fs.stat with detail adds what
// Finder's Get Info shows: the permission bits, the owner and group, the times, a folder's number of items, and for a
// symlink what it says, where it leads and whether that is there, and for a file the type the file page opens it as (its
// first bytes read where the name cannot tell, #7974). Nothing is read that fs.stat would refuse: the path passes the
// same guard, and a link is looked at as itself first (its folder resolved, the link not followed).
//
// The platform stat/name/count core lives in machineops/local/fileinfo; this file keeps the Node path guard and the
// PathStat projection.

// maxInfoItems bounds the count of a folder's entries (a folder of millions is "more than 10 000").
const maxInfoItems = fileinfo.MaxItems

// fileOwner is the engine's owner metadata type, shared via the larkgate package. The platform
// stat implementation used to fill it lives in machineops/local/fileinfo; files_info_sys.go maps
// that core value onto this shared shape.
type fileOwner = larkgate.FileOwner

func (n *Node) statDetail(asked, cwd string) PathStat {
	s := PathStat{Path: asked, Kind: "missing"}
	p := n.resolvePath(asked, cwd)
	if p == "" {
		return s
	}
	p = absPath(p) // its own name spelled out too, not only its folder's (a Windows short name, #9891)
	// The link itself: its folder through the guard, its own name not followed.
	dir, err := n.realPath(filepath.Dir(p))
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			s.Kind = "denied"
		}
		return s
	}
	self := filepath.Join(dir, filepath.Base(p))
	if err := n.offLimitsResolved(self); err != nil {
		return s
	}
	lst, err := os.Lstat(self)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			s.Kind = "denied"
		}
		return s
	}
	info, at := lst, self
	if lst.Mode()&fs.ModeSymlink != 0 {
		s.Symlink = true
		if target, err := os.Readlink(self); err == nil {
			s.LinkTarget = target
		}
		real, st, err := n.statSafe(p)
		switch {
		case err == nil:
			s.LinkReal, info, at = real, st, real
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, errTooManyLinks):
			s.LinkBroken = true
		case errors.Is(err, fs.ErrPermission):
			s.Kind = "denied"
			return s
		default: // a link into a secret or iCloud Drive: what it says, nothing about what it leads to
			return s
		}
	}
	switch {
	case s.LinkBroken:
		s.Kind = "link"
	case info.IsDir():
		s.Kind = "dir"
		s.Items, s.ItemsMore = countItems(at)
	default:
		// A device node, socket or pipe is "device"/"other", never a regular file card (#ux-review D8).
		s.Kind = pathKindOf(info.Mode(), false)
		if s.Kind == "file" {
			s.Size = info.Size()
			if info.Mode().IsRegular() {
				s.Mime = mimeAt(p, at)
			}
		}
	}
	mode := unixMode(info.Mode())
	s.Mode = &mode
	mt := info.ModTime()
	s.ModTime = &mt
	if o := fileInfoSys(info, at); o.OK {
		s.Owner, s.Group = userName(o.UID), groupName(o.GID)
		if !o.Ctime.IsZero() {
			s.ChangeTime = &o.Ctime
		}
		if o.BirthKnown && !o.Birth.IsZero() {
			s.BirthTime = &o.Birth
		}
	} else if bt := o.Birth; o.BirthKnown && !bt.IsZero() { // Windows: no owner here, a creation time
		s.BirthTime = &bt
	}
	return s
}

// unixMode is a FileMode's permission bits as chmod takes them, with setuid, setgid and sticky.
func unixMode(m fs.FileMode) int { return fileinfo.UnixMode(m) }

// countItems counts a folder's entries, up to maxInfoItems (more: true).
func countItems(dir string) (*int, bool) { return fileinfo.CountItems(dir) }

// userName resolves a uid's display name with the shared cache.
func userName(uid int) string { return fileinfo.UserName(uid) }

// groupName resolves a gid's display name with the shared cache.
func groupName(gid int) string { return fileinfo.GroupName(gid) }
