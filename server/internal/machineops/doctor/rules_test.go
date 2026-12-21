package doctor_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/archguard/domainrules"
)

// The domain rules for this package and the code that imports it.
func TestDomainRules(t *testing.T) { domainrules.Check(t) }
