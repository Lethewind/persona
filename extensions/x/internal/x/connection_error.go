package x

import (
	"errors"
	"fmt"
)

func (c *Connector) connectionError(err error) string {
	var rl *rateLimited
	var permission *permissionFailure
	switch {
	case errors.Is(err, errUnauthorized):
		return c.tx.wrongKeys
	case errors.Is(err, errForbidden):
		if errors.As(err, &permission) {
			switch permission.reason {
			case "client-not-enrolled":
				return c.tx.permissionProject
			case "unsupported-authentication":
				return c.tx.permissionUser
			case "insufficient_scope", "bookmark.read":
				return c.tx.permissionScope
			}
		}
		return c.tx.forbidden
	case errors.Is(err, errCredits):
		return c.tx.noCredits
	case errors.Is(err, errNotFound):
		return c.tx.accountNotFound
	case errors.As(err, &rl):
		if rl.UsageCap {
			return fmt.Sprintf(c.tx.usageCap, c.clock(rl.Until))
		}
		return fmt.Sprintf(c.tx.rateLimited, c.clock(rl.Until))
	default:
		return c.tx.unreachable
	}
}
