package pushburst

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
)

// CollapseID keeps alert namespaces and managers apart without exposing their IDs to the transport.
func CollapseID(namespace, manager, id string) string {
	sum := sha256.New()
	sum.Write([]byte(namespace + "\x00"))
	sum.Write(binary.AppendUvarint(nil, uint64(len(manager))))
	sum.Write([]byte(manager))
	sum.Write([]byte(id))
	return namespace + ":" + hex.EncodeToString(sum.Sum(nil)[:16])
}
