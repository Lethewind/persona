package curate

import (
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// coreSlotHint preserves the package-local helper for tests; the shared
// high-precision weak core-slot resolver lives in internal/settle/slot_hint.go.
func coreSlotHint(e *entry.Entry) (string, bool) {
	return settle.CoreSlotHint(e)
}
