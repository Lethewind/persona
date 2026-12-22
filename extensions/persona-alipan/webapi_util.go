package main

import "strings"

// replaceHost replaces the scheme+host prefix of a URL, tolerating an optional
// leading "www." on the old host.
func replaceHost(u, oldPrefix, newPrefix string) string {
	if strings.HasPrefix(u, oldPrefix) {
		return newPrefix + strings.TrimPrefix(u, oldPrefix)
	}
	oldHost := strings.TrimPrefix(oldPrefix, "https://")
	alt := "https://" + strings.TrimPrefix(oldHost, "www.")
	if strings.HasPrefix(u, alt) {
		return newPrefix + strings.TrimPrefix(u, alt)
	}
	return u
}
