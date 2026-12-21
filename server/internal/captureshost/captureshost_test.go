package captureshost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func TestPortUnprovidedByDefault(t *testing.T) {
	if InBuild(moduleswitch.Set{}) {
		t.Fatal("port should not be provided without the composition root")
	}
	if l, ok := New(moduleswitch.Set{}, nil); ok || l != nil {
		t.Fatalf("New = (%v, %v), want (nil, false)", l, ok)
	}
	if InBuild(moduleswitch.Off(ModuleID)) {
		t.Fatal("port should be off when the module is switched off")
	}
	if l, ok := New(moduleswitch.Off(ModuleID), nil); ok || l != nil {
		t.Fatalf("New(off) = (%v, %v), want (nil, false)", l, ok)
	}
}

func TestModuleID(t *testing.T) {
	if ModuleID != "captures" {
		t.Fatalf("ModuleID = %q, want captures", ModuleID)
	}
}
