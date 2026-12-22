// Package guestworkspace defines the bounded private-chat workspace tools.
//
//persona:layer library
package guestworkspace

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/netip"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	Method    = "plugins.larkx_dm_workspace"
	MaxCalls  = 6
	MaxResult = 8 << 10
	MaxTotal  = 24 << 10
	// GuestDuration bounds a native guest research turn: the model may make several tool rounds, so it is a hard
	// ceiling for the request's revision reads and tool budget.
	GuestDuration = 5 * time.Minute
)

const (
	CodeSearch = "workspace_code_search"
	CodeRead   = "workspace_code_read"
	LogRead    = "workspace_log_read"
	RDSRead    = "workspace_rds_read"
	HiveRead   = "workspace_hive_read"
	DoradoRead = "workspace_dorado_read"
)

var names = []string{CodeSearch, CodeRead, LogRead, RDSRead, HiveRead, DoradoRead}

func Names() []string { return append([]string(nil), names...) }

type shape struct {
	description string
	required    []string
	optional    []string
}

var shapes = map[string]shape{
	CodeSearch: {"Search approved source code for a literal keyword.", []string{"keyword"}, []string{"path"}},
	CodeRead:   {"Read a bounded line range in an approved source file.", []string{"path", "first_line", "last_line"}, nil},
	LogRead:    {"Read one bounded page of approved diagnostic logs.", []string{"keyword", "start", "end"}, nil},
	RDSRead:    {"Run an approved indexed read template.", []string{"key", "start", "end"}, nil},
	HiveRead:   {"Read approved warehouse table metadata.", nil, nil},
	DoradoRead: {"Read approved scheduled-task status.", []string{"start", "end"}, nil},
}

func Tools() []proto.Tool {
	out := make([]proto.Tool, 0, len(names))
	for _, name := range names {
		s := shapes[name]
		required := append([]string{"request_id", "resource"}, s.required...)
		properties := make(map[string]map[string]string)
		for _, key := range append(append([]string(nil), required...), s.optional...) {
			typ := "string"
			if key == "first_line" || key == "last_line" {
				typ = "integer"
			}
			properties[key] = map[string]string{"type": typ}
		}
		schema, _ := json.Marshal(map[string]any{"type": "object", "additionalProperties": false, "required": required, "properties": properties})
		out = append(out, proto.Tool{Name: name, Description: s.description + " Pass the current request_id and an approved resource alias. Times use RFC3339.", InputSchema: schema})
	}
	return out
}

var aliasPattern = lazyre.New(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func Alias(value string) bool { return aliasPattern.MatchString(value) }

func ValidPath(path string) bool {
	if path == "." || len(path) > 512 || strings.ContainsAny(path, `\:`) || !fs.ValidPath(path) ||
		strings.ContainsFunc(path, unicode.IsControl) {
		return false
	}
	for _, part := range strings.Split(strings.ToLower(path), "/") {
		if strings.HasPrefix(part, ".") || strings.Contains(part, "credential") || strings.Contains(part, "secret") ||
			strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key") || strings.HasSuffix(part, ".log") ||
			part == "config" || part == "configs" || part == "logs" || part == "dumps" || part == "secrets" {
			return false
		}
	}
	return true
}

func Parse(name string, input json.RawMessage) (assistantwire.LarkxWorkspaceQuery, error) {
	var q assistantwire.LarkxWorkspaceQuery
	s, ok := shapes[name]
	if !ok || len(input) > 2048 {
		return q, errors.New("workspace tool is not allowed")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(input, &fields); err != nil {
		return q, errors.New("invalid workspace parameters")
	}
	required := append([]string{"request_id", "resource"}, s.required...)
	for _, key := range required {
		if len(fields[key]) == 0 || string(fields[key]) == "null" {
			return q, errors.New("missing workspace parameter")
		}
	}
	allowed := append(required, s.optional...)
	for key := range fields {
		found := false
		for _, candidate := range allowed {
			found = found || candidate == key
		}
		if !found {
			return q, errors.New("workspace parameter is not allowed")
		}
	}
	if err := json.Unmarshal(input, &q); err != nil || !Alias(q.Resource) || q.RequestID == "" || len(q.RequestID) > 200 {
		return q, errors.New("invalid workspace parameters")
	}
	if (name == CodeRead || q.Path != "") && !ValidPath(q.Path) {
		return q, errors.New("path is outside the workspace scope")
	}
	if name == CodeRead && (q.FirstLine < 1 || q.LastLine < q.FirstLine || q.LastLine-q.FirstLine >= 80) {
		return q, errors.New("invalid source line range")
	}
	if (name == CodeSearch || name == LogRead) && !boundedLiteral(q.Keyword, 120) {
		return q, errors.New("invalid search keyword")
	}
	if name == RDSRead && !Alias(q.Key) {
		return q, errors.New("invalid template key")
	}
	if name == LogRead || name == RDSRead || name == DoradoRead {
		start, e1 := time.Parse(time.RFC3339, q.Start)
		end, e2 := time.Parse(time.RFC3339, q.End)
		if e1 != nil || e2 != nil || !end.After(start) || end.Sub(start) > 15*time.Minute {
			return q, errors.New("query window must be at most 15 minutes")
		}
	}
	return q, nil
}

func boundedLiteral(value string, max int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= max && utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl)
}

var restricted = lazyre.New(`(?i)-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(?:sk|rk|pk)-[A-Za-z0-9_-]{16,}\b|\b(?:gh[pousr]_|github_pat_)[A-Za-z0-9_]{20,}\b|\b(?:authorization|access[_-]?token|refresh[_-]?token|client[_-]?secret|password|passwd|cookie)\b(?:\\?['"])?[[:space:]]*[:=][[:space:]]*\S+|\bbearer[[:space:]]+[A-Za-z0-9_-]{12,}|\b[\w.+-]+@[\w.-]+\.[A-Za-z]{2,}\b|\b(?:[a-z0-9-]+\.)+(?:internal|intranet|local|localhost)\b`)
var ipTokens = lazyre.New(`[0-9a-fA-F.:]{3,}`)

func isASCIIWord(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func isRestrictedAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsValid() && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast())
}

func parseRestrictedIPCandidate(candidate string) bool {
	candidate = strings.Trim(candidate, ".")
	if candidate == "" {
		return false
	}
	if ip, err := netip.ParseAddr(candidate); err == nil {
		return isRestrictedAddr(ip)
	}
	if addrPort, err := netip.ParseAddrPort(candidate); err == nil {
		return isRestrictedAddr(addrPort.Addr())
	}
	return false
}

func Restricted(text string) bool {
	if restricted.MatchString(text) {
		return true
	}
	for _, loc := range ipTokens.FindAllStringIndex(text, -1) {
		token := text[loc[0]:loc[1]]
		if loc[0] > 0 && isASCIIWord(text[loc[0]-1]) {
			if colon := strings.IndexByte(token, ':'); colon >= 0 {
				token = token[colon+1:]
			} else {
				continue
			}
		}
		if loc[1] < len(text) && isASCIIWord(text[loc[1]]) {
			if colon := strings.LastIndexByte(token, ':'); colon >= 0 {
				token = token[:colon]
			} else {
				continue
			}
		}
		if strings.HasPrefix(token, ":") && (!strings.HasPrefix(token, "::") || strings.HasPrefix(token, ":::")) {
			token = token[1:]
		}
		if strings.HasSuffix(token, ":") && (!strings.HasSuffix(token, "::") || strings.HasSuffix(token, ":::")) {
			token = token[:len(token)-1]
		}
		if parseRestrictedIPCandidate(token) {
			return true
		}
		if strings.Contains(token, ".") && strings.Contains(token, ":") {
			for _, seg := range strings.Split(token, ":") {
				if strings.Contains(seg, ".") && parseRestrictedIPCandidate(seg) {
					return true
				}
			}
		}
	}
	return false
}

// ProviderResult accepts only the bounded text response from an approved read provider.
func ProviderResult(result proto.ToolResult) (string, error) {
	if result.IsError || len(result.Content) != 1 || result.Content[0].Type != "text" {
		return "", errors.New("workspace provider did not return evidence")
	}
	content := result.Content[0].Text
	if len(content) > MaxResult || strings.TrimSpace(content) == "" || !utf8.ValidString(content) || Restricted(content) {
		return "", errors.New("workspace evidence did not pass review")
	}
	return content, nil
}
