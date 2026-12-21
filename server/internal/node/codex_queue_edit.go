package node

import "context"

// Edit and Delete both withdraw one entry. Edit uses the returned pre-edit queue
// to restore that entry to the composer's original index. The validation and
// wire orchestration live in the engine Driver.
func (n *Node) editCodexQueue(ctx context.Context, id string, keep []int, expected []string) ([]string, error) {
	return n.cdxDriver().EditCodexQueue(ctx, id, keep, expected)
}
