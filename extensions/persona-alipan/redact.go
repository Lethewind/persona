package main

import "regexp"

// tokenPattern matches assignment-style secrets such as accessToken=xxx or
// "access_token": "xxx". The capture group keeps the key name.
var tokenPattern = regexp.MustCompile(
	`(?i)((?:access[_-]?token|refresh[_-]?token|secure[_-]?refresh[_-]?token|authorization|cookie|ticketId)["']?\s*[:=]\s*["']?)([A-Za-z0-9_\-\.]{12,})`)

// bearerPattern matches Authorization header values.
var bearerPattern = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9_\-\.]{12,}`)

// passwordPattern covers share passwords when they appear in raw output; the
// share code itself is returned only through the dedicated share tool result.
var passwordPattern = regexp.MustCompile(`(?i)((?:sharePwd|share_password|提取码)["']?\s*[:：=]\s*["']?)([A-Za-z0-9]{4})`)

func redactOutput(s string) string {
	s = redactTokenLike(s)
	s = passwordPattern.ReplaceAllString(s, "${1}<redacted>")
	return s
}
