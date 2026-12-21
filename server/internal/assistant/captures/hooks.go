package captures

import "slices"

// Quick capture's test hooks (#7891): what only the root's storage-checks test takes of the read plane — the kinds
// and statuses the POST validation and the GET filter accept, which the manager migrations' CHECK constraints must
// match. The sort-round and batch hooks moved with the write engine into internal/modules/captures behind
// internal/captureshost in PR-C3 (#35361). The root captures_test.go stays as the Service/HTTP wiring layer (route
// binding, the fake hub, devices, pushes and the briefing); the pure engine cases live in modules/captures.

// StoredKinds are the kinds a capture may have, a copy of what POST /api/v1/assistant/captures checks against.
func StoredKinds() []string { return slices.Clone(captureKinds) }

// StoredStatuses are the statuses a capture may have, a copy of what GET /api/v1/assistant/captures checks against.
func StoredStatuses() []string { return slices.Clone(captureStatuses) }
