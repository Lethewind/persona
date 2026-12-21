package node

import agytranscript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"

// Constructors for the aliased AGY transcript read-model types. The model
// structs keep exported type names but unexported fields, so composite literals
// go through these constructors and the generated setters.
func newAgyStep() *agyStep                 { return agytranscript.NewAgyStep() }
func newAgyToolCall() *agyToolCall         { return agytranscript.NewAgyToolCall() }
func newAgyHistory() *agyHistory           { return agytranscript.NewAgyHistory() }
func newAgyRevision() *agyRevision         { return agytranscript.NewAgyRevision() }
func newAgyMedia() *agyMedia               { return agytranscript.NewAgyMedia() }
func newAgyPreview() *agyPreview           { return agytranscript.NewAgyPreview() }
func newAgyTurnEvidence() *agyTurnEvidence { return agytranscript.NewAgyTurnEvidence() }
