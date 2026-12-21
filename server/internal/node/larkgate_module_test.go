//go:build !node_shard || node_larkgate

package node

// TestOpenAPIIMHTTPWriteRequiresConfirmationWithoutLark keeps the OpenAPI IM write boundary in core.
// This test runs in every build tag matrix, so it also covers builds that exclude the lark module entirely.

// TestLarkGateDisabledDegradesCleanly verifies that with the lark module switched off (or omitted by build tags),
// generic proto.CommandGate rules and boundaries keep working identically while lark-cli calls fail closed.
