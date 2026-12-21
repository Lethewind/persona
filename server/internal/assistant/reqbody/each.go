package reqbody

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// EachOf runs call once per entry of a list parameter (#36519): args with many (an array of strings, at most max) are
// called once per entry with that entry as one and many left out, and the answers come back one line each, a refusal
// named as such, so one entry's refusal does not stop the rest. Without many, call gets args unchanged. The call is a
// refusal only when every entry is refused.
func EachOf(args json.RawMessage, one, many string, max int, call func(json.RawMessage) (string, error)) (string, error) {
	var top map[string]json.RawMessage
	if json.Unmarshal(args, &top) != nil {
		return call(args)
	}
	raw, ok := top[many]
	if !ok {
		return call(args)
	}
	if _, both := top[one]; both {
		return "", fmt.Errorf("arguments: %s and %s are alternatives: send one", one, many)
	}
	var entries []string
	if err := json.Unmarshal(raw, &entries); err != nil || len(entries) == 0 || len(entries) > max {
		return "", fmt.Errorf("arguments: %s takes 1 to %d strings", many, max)
	}
	delete(top, many)
	var b strings.Builder
	var seen []string
	refused := 0
	for _, entry := range entries {
		if entry = strings.TrimSpace(entry); entry == "" || slices.Contains(seen, entry) {
			continue
		}
		seen = append(seen, entry)
		top[one], _ = json.Marshal(entry)
		single, err := json.Marshal(top)
		if err != nil {
			return "", err
		}
		out, err := call(single)
		if err != nil {
			refused++
			fmt.Fprintf(&b, "%s: refused: %s\n", entry, oneLine(err.Error()))
			continue
		}
		fmt.Fprintf(&b, "%s: %s\n", entry, oneLine(out))
	}
	text := strings.TrimSuffix(b.String(), "\n")
	if len(seen) == 0 {
		return "", fmt.Errorf("arguments: %s has no non-empty entry", many)
	}
	if refused == len(seen) {
		return "", fmt.Errorf("%s", text)
	}
	return text, nil
}

func oneLine(s string) string {
	return string(bytes.Join(bytes.Fields([]byte(s)), []byte(" ")))
}
