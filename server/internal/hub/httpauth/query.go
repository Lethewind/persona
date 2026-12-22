package httpauth

import (
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	loggedQueryLimit  = 200 // Bytes, including the leading question mark and any truncation marker.
	loggedQueryHidden = "…"
)

// Short ASCII identifiers cover API option names and keep arbitrary text and delimiters out of the log.
var loggedQueryName = lazyre.New(`^[a-z][a-z0-9_]{0,31}$`)

// Only allowlisted paging and read options can keep scalar values. Search terms and IDs can look like numbers too.
var loggedQueryValueNames = map[string]bool{
	"after_seq":               true,
	"agents_only":             true,
	"around_seq":              true,
	"before_seq":              true,
	"closed_limit":            true,
	"counts":                  true,
	"cross_machine_hierarchy": true,
	"facets":                  true,
	"first":                   true,
	"fold_background":         true,
	"fold_classes":            true,
	"fold_work":               true,
	"from_seq":                true,
	"highlights":              true,
	"include_archived":        true,
	"include_before_clear":    true,
	"include_hidden":          true,
	"lazy_images":             true,
	"limit":                   true,
	"meta_only":               true,
	"offset":                  true,
	"page":                    true,
	"page_size":               true,
	"paginate":                true,
	"preview":                 true,
	"radius":                  true,
	"refresh":                 true,
	"rev":                     true,
	"revision":                true,
	"roots":                   true,
	"since_seq":               true,
	"snapshot":                true,
	"summary":                 true,
	"through_seq":             true,
	"timeline_meta":           true,
	"turns":                   true,
	"user_inputs":             true,
	"with_counts":             true,
	"with_space_order":        true,
}

// LoggedQueryShape summarizes decoded query parameters. It sorts by name and lists repeated values in request order.
func LoggedQueryShape(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	params, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "?" + loggedQueryHidden
	}

	var shape strings.Builder
	lastWithRoomForMarker := 0
	for _, key := range slices.Sorted(maps.Keys(params)) {
		name := key
		plainName := loggedQueryName.MatchString(key)
		if !plainName {
			name = "?"
		}
		showValue := plainName && loggedQueryValueNames[key] && !loggedQueryCredential(key)
		for _, value := range params[key] {
			if value != "" && (!showValue || !loggedQueryScalar(value)) {
				value = loggedQueryHidden
			}
			// Clip at a whole parameter so neither a name nor a UTF-8 marker is cut in half.
			end := shape.Len() + len(name) + len(value) + 2 // Separator and equals sign.
			if end > loggedQueryLimit {
				return shape.String()[:lastWithRoomForMarker] + loggedQueryHidden
			}
			if shape.Len() == 0 {
				shape.WriteByte('?')
			} else {
				shape.WriteByte('&')
			}
			shape.WriteString(name)
			shape.WriteByte('=')
			shape.WriteString(value)
			if end+len(loggedQueryHidden) <= loggedQueryLimit {
				lastWithRoomForMarker = end
			}
		}
	}
	return shape.String()
}

func loggedQueryScalar(value string) bool {
	return value == "true" || value == "false" ||
		(len(value) > 0 && len(value) <= 9 && strings.Trim(value, "0123456789") == "")
}

func loggedQueryCredential(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case "key", "api_key", "apikey", "code", "passcode", "pin", "passwd", "signature", "sig", "auth", "authorization", "state", "pair":
		return true
	}
	return strings.Contains(name, "token") || strings.Contains(name, "secret") || strings.Contains(name, "password")
}
