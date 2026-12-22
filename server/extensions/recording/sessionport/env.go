package sessionport

import (
	"errors"
	"fmt"
	"os"
)

// Environment variables the host injects into one authorized recording run.
// The token is per run instance and is revoked when that run exits, is replaced
// or is disabled.
const (
	EnvSocket = "PERSONA_SESSION_BRIDGE_SOCKET"
	EnvToken  = "PERSONA_SESSION_BRIDGE_TOKEN"
)

// ErrConfigMissing says the host did not grant both the socket and token.
var ErrConfigMissing = errors.New("sessionport: host did not grant a session bridge socket and token")

// FromEnv builds a client from the host-injected environment. It fails closed
// when either value is absent or empty.
func FromEnv() (*Client, error) {
	socket, token := os.Getenv(EnvSocket), os.Getenv(EnvToken)
	switch {
	case socket == "" && token == "":
		return nil, ErrConfigMissing
	case socket == "":
		return nil, fmt.Errorf("%w: %s is missing", ErrConfigMissing, EnvSocket)
	case token == "":
		return nil, fmt.Errorf("%w: %s is missing", ErrConfigMissing, EnvToken)
	}
	return NewClient(socket, token)
}
