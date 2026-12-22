package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	defaultWaitSeconds = 25
	minWaitSeconds     = 1
	maxWaitSeconds     = 50
	defaultMaxSteps    = 40
	minConfigMaxSteps  = 10
	maxConfigMaxSteps  = 60
	minTaskMaxSteps    = 5
	maxTaskMaxSteps    = 60
	waitTimeoutSlack   = 15 * time.Second
	defaultListLimit   = 10
	maxListLimit       = 50
	maxGoalChars       = 4000
	maxAnswerChars     = 2000
	maxSteerChars      = 4000
	maxDeviceSel       = 64
)

var (
	taskIDRe    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	uuidRe      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	convIDRe    = regexp.MustCompile(`^(?:pp|mcp)-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	deviceIDRe  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	uriSchemeRe = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*)://`)
)

func validTaskID(id string) error {
	if !taskIDRe.MatchString(id) {
		return fmt.Errorf("%w: task_id must match [A-Za-z0-9_-]{1,128}", errInvalidArgument)
	}
	return nil
}

func validConversationID(id string) error {
	if !convIDRe.MatchString(id) {
		return fmt.Errorf("%w: conversation_id must match pp-<lowercase-uuid> or mcp-<lowercase-uuid>", errInvalidArgument)
	}
	return nil
}

func validRequestUUID(id string) error {
	if !uuidRe.MatchString(id) {
		return fmt.Errorf("%w: request_id must be a canonical lowercase UUID", errInvalidArgument)
	}
	return nil
}

func validDeviceID(id string) bool {
	return deviceIDRe.MatchString(id)
}

func validDeviceSelector(raw string) (string, error) {
	sel := strings.TrimSpace(raw)
	if len([]rune(sel)) > maxDeviceSel {
		return "", fmt.Errorf("%w: device selector must be at most %d characters", errInvalidArgument, maxDeviceSel)
	}
	for _, r := range sel {
		if r == 0 || unicode.IsControl(r) {
			return "", fmt.Errorf("%w: device selector contains unsupported control characters", errInvalidArgument)
		}
	}
	return sel, nil
}

func validTextInput(value, name string, maxChars int) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || len([]rune(trimmed)) > maxChars {
		return "", fmt.Errorf("%w: %s must be nonempty and at most %d characters", errInvalidArgument, name, maxChars)
	}
	for _, r := range trimmed {
		if r == 0 || (unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t') {
			return "", fmt.Errorf("%w: %s contains unsupported control characters", errInvalidArgument, name)
		}
	}
	return trimmed, nil
}

// rejectAppURIScheme blocks custom app URI schemes / deep links (taobao://, alipays://,
// meituan://, weixin://, intent://, etc.) in user goals or follow-up instructions while
// permitting ordinary http:// and https:// web page references.
func rejectAppURIScheme(text, field string) error {
	matches := uriSchemeRe.FindAllStringSubmatch(text, -1)
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		scheme := strings.ToLower(m[1])
		if scheme == "http" || scheme == "https" {
			continue
		}
		return fmt.Errorf(
			"%w: %s must not contain app URI scheme / deep link (%s://); describe the app name and normal UI navigation instead",
			errInvalidArgument, field, scheme,
		)
	}
	return nil
}

// rejectAnyURIScheme unconditionally rejects any URI scheme (including http:// or https://)
// in launch_app targets, enforcing the anti-fraud red line before touching the phone.
func rejectAnyURIScheme(appTarget string) error {
	trimmed := strings.TrimSpace(appTarget)
	if strings.Contains(trimmed, "://") || uriSchemeRe.MatchString(trimmed) {
		return errors.New("URI schemes / deep links (://) are strictly forbidden in launch_app; use a package name or app label from list_apps instead")
	}
	return nil
}

func collectScrubTokens(first string, more ...string) []string {
	seen := make(map[string]struct{}, 1+len(more))
	out := make([]string, 0, 1+len(more))
	add := func(raw string) {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			return
		}
		if _, ok := seen[tok]; ok {
			return
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
	}
	add(first)
	for _, tok := range more {
		add(tok)
	}
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

func scrubSecrets(text string, secrets []string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}
	out := text
	for _, secret := range secrets {
		if secret != "" {
			out = strings.ReplaceAll(out, secret, "[redacted]")
		}
	}
	return out
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
