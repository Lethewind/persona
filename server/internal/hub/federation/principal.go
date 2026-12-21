package federation

import "context"

// principalOf projects the root authenticated principal for peer admission.
func principalOf(ctx context.Context, h Host) Principal { return h.PrincipalOf(ctx) }
