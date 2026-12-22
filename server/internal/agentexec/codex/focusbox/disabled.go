//go:build !windows

package focusbox

import "errors"

var errUnavailable = errors.New("outbox not built")

func (Client) Intercept(string, string, func() bool) (string, bool, error) {
	return "", true, errUnavailable
}
func (Client) Control([]byte) (any, error) { return nil, errUnavailable }
