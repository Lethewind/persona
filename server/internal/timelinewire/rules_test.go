package timelinewire_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/archguard/domainrules"
)

// The domain rules for this generated contract package.
func TestDomainRules(t *testing.T) { domainrules.Check(t) }
