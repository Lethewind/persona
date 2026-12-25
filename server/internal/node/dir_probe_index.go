package node

import (
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
)

var errDirUnavailable = errors.New("directory unavailable")

func (n *Node) dirReadable(dir string, deadline time.Time) (string, bool) {
	if n == nil {
		return localpath.ProbeDirectory(dir)
	}
	return n.dirProbes.Readable(dir, deadline, localpath.ProbeDirectory)
}

func (n *Node) resolveReadableDir(dir string, deadline time.Time) (string, error) {
	real, ok := n.dirReadable(dir, deadline)
	if !ok {
		return "", errDirUnavailable
	}
	return real, nil
}
