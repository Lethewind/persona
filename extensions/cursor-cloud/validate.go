package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const (
	maxPrompt = 100000
	maxURL    = 2048
)

var (
	idPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	modelPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	refPattern    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/@+-]{0,255}$`)
	cursorPattern = regexp.MustCompile(`^[A-Za-z0-9._~:/+=-]{1,512}$`)
)

// decode reads tool arguments strictly: unknown fields and trailing values are errors.
func decode(raw json.RawMessage, out any) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("invalid arguments: %s", clipText(err.Error(), 200))
	}
	if dec.More() {
		return errors.New("invalid arguments: trailing JSON value")
	}
	return nil
}

// validID accepts a v1 agent id (bc-<uuid>): letters, digits, '-' and '_' only, so "..", "/", whitespace and control
// characters never reach a request path.
func validID(id string) error {
	if !idPattern.MatchString(id) {
		return errors.New("invalid Cursor agent id (expected something like bc-00000000-0000-0000-0000-000000000001)")
	}
	return nil
}

// validRunID accepts a v1 run id (run-<uuid>) under the same rules.
func validRunID(id string) error {
	if !idPattern.MatchString(id) {
		return errors.New("invalid Cursor run id (expected something like run-00000000-0000-0000-0000-000000000001)")
	}
	return nil
}

func validModel(model string) error {
	if !modelPattern.MatchString(model) {
		return errors.New("invalid model id; use one from cursorcloud_models or \"default\"")
	}
	return nil
}

// validRef accepts a branch name or commit SHA usable as a git ref.
func validRef(ref, what string) error {
	if !refPattern.MatchString(ref) || strings.Contains(ref, "..") || strings.Contains(ref, "//") || strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".lock") {
		return fmt.Errorf("invalid %s", what)
	}
	return nil
}

// validHTTPS checks a public https URL without credentials, query or fragment.
func validHTTPS(raw, what string) (*url.URL, error) {
	if raw == "" || len(raw) > maxURL || strings.ContainsAny(raw, " \t\r\n\x00") {
		return nil, fmt.Errorf("invalid %s", what)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%s must be an https URL without credentials", what)
	}
	return u, nil
}

func validRepository(raw string) error {
	u, err := validHTTPS(raw, "repository URL")
	if err != nil {
		return err
	}
	if parts := strings.Split(strings.Trim(u.Path, "/"), "/"); len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return errors.New("repository must look like https://github.com/<owner>/<repo>")
	}
	return nil
}

func validPRURL(raw string) error {
	_, err := prRepository(raw)
	return err
}

// prRepository checks https://<host>/<owner>/<repo>/pull/<number> and returns the repository URL
// https://<host>/<owner>/<repo>, which v1 requires next to prUrl on the same repos entry.
func prRepository(raw string) (string, error) {
	u, err := validHTTPS(raw, "pull request URL")
	if err != nil {
		return "", err
	}
	const want = "pull request URL must look like https://github.com/<owner>/<repo>/pull/<number>"
	parts := strings.Split(strings.TrimSuffix(u.Path, "/"), "/")
	if len(parts) != 5 || parts[0] != "" || parts[1] == "" || parts[2] == "" || parts[3] != "pull" || !digits(parts[4]) {
		return "", errors.New(want)
	}
	for _, p := range parts[1:3] {
		if p == "." || p == ".." || strings.ContainsAny(p, "%\\") {
			return "", errors.New(want)
		}
	}
	return "https://" + u.Host + "/" + parts[1] + "/" + parts[2], nil
}

func digits(s string) bool {
	if s == "" || len(s) > 12 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func validPrompt(text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("prompt is required")
	}
	if len([]rune(text)) > maxPrompt {
		return fmt.Errorf("prompt is longer than %d characters", maxPrompt)
	}
	for _, r := range text {
		if r == 0 || (r < 32 && r != '\n' && r != '\t' && r != '\r') {
			return errors.New("prompt contains control characters")
		}
	}
	return nil
}

// validArtifactPath accepts the relative path cursorcloud_artifacts lists (such as artifacts/screenshot.png).
func validArtifactPath(path string) error {
	bad := path == "" || len(path) > 1024 || strings.HasPrefix(path, "/") || strings.Contains(path, "\\") || strings.Contains(path, "://")
	for _, seg := range strings.Split(path, "/") {
		if seg == ".." || seg == "." || seg == "" {
			bad = true
		}
	}
	for _, r := range path {
		if r < 32 || r == 0x7f {
			bad = true
		}
	}
	if bad {
		return errors.New("artifact path must be a relative path from cursorcloud_artifacts, such as artifacts/screenshot.png")
	}
	return nil
}

func validCursor(cursor string) error {
	if cursor != "" && !cursorPattern.MatchString(cursor) {
		return errors.New("invalid page cursor")
	}
	return nil
}

// safeLink returns raw when it is an https link the apps may open, else "".
func safeLink(raw string) string {
	if raw == "" || len(raw) > maxURL || strings.ContainsAny(raw, " \t\r\n\x00") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return raw
}
