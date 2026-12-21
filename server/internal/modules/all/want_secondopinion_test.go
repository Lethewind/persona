//go:build !persona_without_second_opinion && !persona_core_only

package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func init() { wantStandards = append(wantStandards, "second-opinion") }

func TestSecondOpinionHasOneStandardProducer(test *testing.T) {
	count := 0
	for _, program := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if program.Module != "second-opinion" {
			continue
		}
		count++
		manifest, err := extension.Parse(program.Manifest)
		if err != nil || !slices.Equal(manifest.Permissions.Hub, []string{extension.ScopeReviewRun, extension.ScopeModelsCatalogRead}) || len(manifest.MCPTools()) != 1 || manifest.ID != program.Module || program.Subcommand != manifest.ID || program.Run == nil || !program.EnabledByDefault || len(program.Locales) != 3 {
			test.Fatalf("invalid standard review program: %v", err)
		}
	}
	if count != 1 {
		test.Fatalf("got %d standard review producers", count)
	}
	for _, module := range Builtin() {
		if module.Info().ID == "second-opinion" {
			test.Fatal("review still registered in the module kernel")
		}
	}
}
