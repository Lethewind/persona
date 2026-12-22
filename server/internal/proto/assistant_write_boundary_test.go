package proto

import "testing"

func TestAssistantWriteBoundaryValidate(t *testing.T) {
	t.Parallel()

	for _, mode := range []AssistantWriteMode{"", AssistantWriteOff, AssistantWriteConfirm, AssistantWriteEnforce} {
		p := AssistantWriteBoundary{Mode: mode}
		if err := p.Validate(); err != nil {
			t.Errorf("Validate(mode=%q) = %v, want nil", mode, err)
		}
	}
	if err := (AssistantWriteBoundary{Mode: "unknown"}).Validate(); err == nil {
		t.Error("Validate(mode=unknown) = nil, want error")
	}

	validRoots := []string{
		"/work",
		"/work/",
		"/work/sub",
		"/work/../notes",
		"~/notes",
		"~/notes/",
		"~/work/sub",
		"~/work/../notes",
		"~/..notes",
	}
	for _, root := range validRoots {
		t.Run("valid_"+root, func(t *testing.T) {
			t.Parallel()
			p := AssistantWriteBoundary{Mode: AssistantWriteEnforce, WritableRoots: []string{root}}
			if err := p.Validate(); err != nil {
				t.Errorf("Validate(root=%q) = %v, want nil", root, err)
			}
		})
	}

	invalidRoots := []struct {
		name string
		root string
	}{
		{"empty", ""},
		{"relative", "relative/dir"},
		{"root", "/"},
		{"double slash root", "//"},
		{"root dot", "/."},
		{"root dot-dot", "/.."},
		{"parent to root", "/tmp/.."},
		{"nested parent to root", "/a/b/../.."},
		{"bare tilde", "~"},
		{"tilde slash", "~/"},
		{"tilde double slash", "~//"},
		{"tilde dot", "~/."},
		{"tilde nested dot", "~/./."},
		{"tilde dot-dot", "~/.."},
		{"tilde escape parent", "~/../etc"},
		{"tilde parent to home", "~/work/.."},
		{"tilde parent above home", "~/work/../.."},
		{"tilde escape via nested parent", "~/work/../../etc"},
		{"other user tilde", "~other/dir"},
		{"nul byte", "/work\x00"},
		{"newline", "/work\n"},
		{"carriage return", "~/notes\r"},
	}
	for _, tc := range invalidRoots {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			t.Parallel()
			p := AssistantWriteBoundary{Mode: AssistantWriteEnforce, WritableRoots: []string{tc.root}}
			if err := p.Validate(); err == nil {
				t.Errorf("Validate(root=%q) = nil, want error", tc.root)
			}
		})
	}
}
