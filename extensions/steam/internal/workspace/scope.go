package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
)

const steamIDBase = 76561197960265728

var ErrScope = errors.New("invalid or unauthorized workspace scope")

type Scope struct {
	key string
}

func AccountScope(accountID string) (Scope, error) {
	number, err := strconv.ParseUint(accountID, 10, 64)
	if len(accountID) != 17 || err != nil || number <= steamIDBase || number > steamIDBase+(1<<32)-1 {
		return Scope{}, ErrScope
	}
	digest := sha256.Sum256([]byte(accountID))
	return Scope{key: hex.EncodeToString(digest[:])}, nil
}

func PublicScope() Scope {
	return Scope{key: "public"}
}

func SameScope(left, right Scope) bool {
	return left.key != "" && left == right
}

func (scope Scope) Allows(caller Scope) bool {
	return SameScope(scope, caller) || scope == PublicScope() && caller.key != ""
}
