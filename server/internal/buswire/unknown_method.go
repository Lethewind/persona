package buswire

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/rpc"
)

// CodeUnknownMethod is the bus refusal for a method the connected peer does not implement.
const CodeUnknownMethod = "unknown_method"

// IsUnknownMethodErr reports whether a manager or peer does not implement an RPC method.
func IsUnknownMethodErr(err error) bool {
	if err == nil {
		return false
	}
	var coded *rpc.Error
	if errors.As(err, &coded) && (coded.Code == CodeUnknownMethod || coded.Code == "method_not_found") {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unknown method") || strings.Contains(msg, "no handler for") || strings.Contains(msg, "method not found")
}
