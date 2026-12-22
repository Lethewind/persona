package proto

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

type AssistantWriteMode string

const (
	AssistantWriteOff     AssistantWriteMode = "off"
	AssistantWriteConfirm AssistantWriteMode = "confirm"
	AssistantWriteEnforce AssistantWriteMode = "enforce"
)

// AssistantWriteBoundary is an operator policy for the owner's main conversation.
type AssistantWriteBoundary struct {
	Mode          AssistantWriteMode `json:"mode,omitempty"`
	WritableRoots []string           `json:"writable_roots,omitempty"`
	OSSandbox     bool               `json:"os_sandbox,omitempty"`
}

func (p AssistantWriteBoundary) IsZero() bool {
	return p.Mode == "" || p.Mode == AssistantWriteOff
}

func (p AssistantWriteBoundary) Equal(other AssistantWriteBoundary) bool {
	if p.IsZero() && other.IsZero() {
		return true
	}
	return p.Mode == other.Mode && p.OSSandbox == other.OSSandbox && slices.Equal(p.WritableRoots, other.WritableRoots)
}

func (p AssistantWriteBoundary) Validate() error {
	switch p.Mode {
	case "", AssistantWriteOff, AssistantWriteConfirm, AssistantWriteEnforce:
	default:
		return fmt.Errorf("mode must be off, confirm or enforce")
	}
	for _, root := range p.WritableRoots {
		if !validWritableRoot(root) {
			return fmt.Errorf("writable_roots must contain absolute paths or paths under ~/")
		}
	}
	return nil
}

func validWritableRoot(root string) bool {
	if strings.ContainsAny(root, "\x00\r\n") {
		return false
	}
	if rest, ok := strings.CutPrefix(root, "~/"); ok {
		clean := filepath.Clean(rest)
		return clean != "." && clean != ".." &&
			!strings.HasPrefix(clean, ".."+string(filepath.Separator)) &&
			!filepath.IsAbs(clean) && filepath.VolumeName(clean) == "" &&
			!strings.HasPrefix(clean, "/") && !strings.HasPrefix(clean, string(filepath.Separator))
	}
	if !filepath.IsAbs(root) {
		return false
	}
	clean := filepath.Clean(root)
	return clean != filepath.VolumeName(clean)+string(filepath.Separator)
}
