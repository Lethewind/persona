package sessionauth_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPageRoutineAttested(t *testing.T) {
	cases := []struct {
		name string
		ctx  context.Context
		want bool
	}{
		{"unknown identity", context.Background(), false},
		{"explicitly not a routine", sessionauth.WithPageRoutineAttestation(context.Background(), false, ""), false},
		{"known but empty routine", sessionauth.WithPageRoutineAttestation(context.Background(), true, ""), false},
		{"named routine", sessionauth.WithPageRoutineAttestation(context.Background(), true, "routine-1"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sessionauth.PageRoutineAttested(tc.ctx); got != tc.want {
				t.Fatalf("PageRoutineAttested = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPageRoutineDeniedTool(t *testing.T) {
	// The delivery and publishing tools are withheld from every page-bound routine run, verified grant or not.
	for _, name := range []string{"notify_user", "inbox_post", "phone_notify", assistantwire.ArtifactToolName} {
		if !sessionauth.PageRoutineDeniedTool(name) {
			t.Errorf("PageRoutineDeniedTool(%q) = false, want true", name)
		}
	}
	// The page tool is not in the unconditional denied set: a verified run keeps it narrowed to its own page. The
	// fallback filter removes it only for an unverified identity.
	if sessionauth.PageRoutineDeniedTool(sessionauth.PageToolName) {
		t.Error("PageRoutineDeniedTool(page) = true, want false (page is narrowed, not always denied)")
	}
	for _, name := range []string{"kb_search", "todo_list", "a", ""} {
		if sessionauth.PageRoutineDeniedTool(name) {
			t.Errorf("PageRoutineDeniedTool(%q) = true, want false", name)
		}
	}
}

func TestPageRoutineFallbackToolsWithholdsOnlyTheRoutineDependentSet(t *testing.T) {
	tools := []proto.Tool{
		{Name: "kb_search"},
		{Name: sessionauth.PageToolName},
		{Name: "notify_user"},
		{Name: "inbox_post"},
		{Name: "phone_notify"},
		{Name: assistantwire.ArtifactToolName},
		{Name: "todo_list"},
	}
	got := sessionauth.PageRoutineFallbackTools(tools)
	want := []proto.Tool{{Name: "kb_search"}, {Name: "todo_list"}}
	if got == nil {
		t.Fatal("PageRoutineFallbackTools returned nil; want an ordered non-nil list")
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fallback = %#v, want %#v", got, want)
	}
}

func TestPageRoutineFallbackToolsPreservesOrderAndStaysNonNil(t *testing.T) {
	tools := []proto.Tool{{Name: "z_keep"}, {Name: "inbox_post"}, {Name: "a_keep"}}
	got := sessionauth.PageRoutineFallbackTools(tools)
	if want := []proto.Tool{{Name: "z_keep"}, {Name: "a_keep"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order/filter = %#v, want %#v", got, want)
	}
	for _, input := range [][]proto.Tool{nil, {}} {
		out := sessionauth.PageRoutineFallbackTools(input)
		if out == nil || len(out) != 0 {
			t.Fatalf("empty input %#v returned %#v; want a non-nil empty list", input, out)
		}
	}
}
