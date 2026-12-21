package turnfsm_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/archguard/domainrules"
)

// TestDomainRules runs the repository domain-layer rules against the turnfsm
// package (the same hook every server package carries).
func TestDomainRules(t *testing.T) { domainrules.Check(t) }
