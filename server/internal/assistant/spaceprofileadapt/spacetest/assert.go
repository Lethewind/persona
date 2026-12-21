// Package spacetest holds the space-context assertions shared by the assistant root tests.
//
//persona:layer testkit
package spacetest

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// MainOutput asserts that an unscoped conversation keeps the main snapshot and no space heading.
func MainOutput(t *testing.T, label, got string) {
	t.Helper()
	if !strings.Contains(got, "- 在线的电脑：") || strings.Contains(got, "空间的对话") { // i18n-ignore: asserts the rendered Chinese prompt text
		t.Fatalf("%s: expected main snapshot, got:\n%s", label, got)
	}
}

// SpaceOutput asserts a space heading, its current-time line and isolation.
func SpaceOutput(t *testing.T, label, space, wantHead, got string, maxContext int) {
	t.Helper()
	if !strings.HasPrefix(got, wantHead) || !strings.Contains(got, "\n- 现在：") { // i18n-ignore: asserts the rendered Chinese prompt text
		t.Fatalf("%s: expected space %q context, got:\n%s", label, space, got)
	}
	Isolation(t, label, got, maxContext)
}

// Isolation asserts the space block's character bound and the absence of main-only sections.
func Isolation(t *testing.T, label, got string, maxContext int) {
	t.Helper()
	if n := utf8.RuneCountInString(got); n > maxContext {
		t.Fatalf("%s: %d characters exceeds %d", label, n, maxContext)
	}
	for _, leak := range []string{"Agents", "在线的电脑", "飞书", "待办", "知识库", "模型档位", "iPhone", "主对话"} { // i18n-ignore: asserts the rendered Chinese prompt text
		if strings.Contains(got, leak) {
			t.Fatalf("%s: space context leaked %q:\n%s", label, leak, got)
		}
	}
}
