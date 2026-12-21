package compat

import "github.com/nwverse/persona/server/internal/proto"

// ProtocolRejectionHello is the compatibility hello the hub writes on a rejected WebSocket before
// closing it with PolicyViolation. The six keys are the stable client contract; the map keeps this
// legacy wire projection free of a typed record in the shared package.
func ProtocolRejectionHello(serverVersion string, build int64) map[string]any {
	return map[string]any{
		"type":                "hello",
		"server_version":      serverVersion,
		"build":               build,
		"protocol":            proto.Protocol,
		"min_client_protocol": proto.MinClientProtocol,
		"min_app_build":       proto.MinAppBuild,
	}
}

// ProtocolRejectionError is the error frame paired with ProtocolRejectionHello.
func ProtocolRejectionError(code, message string) map[string]any {
	return map[string]any{"type": "error", "code": code, "error": message}
}
