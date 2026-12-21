package modelpool

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ClaudeResult is the parsed `claude -p --output-format json` answer; fields are unexported and read via accessors.
type ClaudeResult struct {
	result  string
	subtype string
	isError bool
	bare    bool // an error whose result was empty: it says only its subtype
	model   string
	millis  int
	usage   aiwire.Usage
}

func (r ClaudeResult) Result() string      { return r.result }
func (r ClaudeResult) Subtype() string     { return r.subtype }
func (r ClaudeResult) IsError() bool       { return r.isError }
func (r ClaudeResult) Bare() bool          { return r.bare }
func (r ClaudeResult) Model() string       { return r.model }
func (r ClaudeResult) Millis() int         { return r.millis }
func (r ClaudeResult) Usage() aiwire.Usage { return r.usage }

// ParseClaudeResult reads the last JSON result line of a `claude -p --output-format json` answer. It tolerates banner
// text, shell-integration escapes (#3412) and the verbose single-line event array (#24079).
func ParseClaudeResult(out string) (ClaudeResult, bool) {
	lines := strings.Split(textfmt.StripTerminalEscapes(out), "\n")
	for l := len(lines) - 1; l >= 0; l-- {
		line := lines[l]
		if r, ok := parseClaudeResultArray(line); ok {
			return r, true
		}
		for i := strings.IndexByte(line, '{'); i >= 0; {
			if r, ok := parseClaudeResultJSON(line[i:]); ok {
				return r, true
			}
			next := strings.IndexByte(line[i+1:], '{')
			if next < 0 {
				break
			}
			i += 1 + next
		}
	}
	return ClaudeResult{}, false
}

// parseClaudeResultArray reads the verbose event array: its last "result" event is the answer.
func parseClaudeResultArray(line string) (ClaudeResult, bool) {
	for i := strings.Index(line, "[{"); i >= 0; {
		var events []json.RawMessage
		if json.Unmarshal([]byte(strings.TrimSpace(line[i:])), &events) == nil {
			for e := len(events) - 1; e >= 0; e-- {
				var head struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(events[e], &head) != nil || head.Type != "result" {
					continue
				}
				if r, ok := parseClaudeResultJSON(string(events[e])); ok {
					return r, true
				}
			}
		}
		next := strings.Index(line[i+1:], "[{")
		if next < 0 {
			break
		}
		i += 1 + next
	}
	return ClaudeResult{}, false
}

func parseClaudeResultJSON(body string) (ClaudeResult, bool) {
	var r struct {
		Result     string                     `json:"result"`
		IsError    bool                       `json:"is_error"`
		Subtype    string                     `json:"subtype"`
		DurationMS int                        `json:"duration_ms"`
		ModelUsage map[string]json.RawMessage `json:"modelUsage"`
		Usage      json.RawMessage            `json:"usage"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &r) != nil || (r.Result == "" && r.Subtype == "" && r.ModelUsage == nil) {
		return ClaudeResult{}, false
	}
	c := ClaudeResult{result: r.Result, subtype: r.Subtype, isError: r.IsError || (r.Subtype != "" && r.Subtype != "success"), millis: r.DurationMS}
	if c.isError && c.result == "" {
		c.result, c.bare = r.Subtype, true
	}
	// Missing or malformed usage must not turn a valid answer into an error.
	var usage aiwire.Usage
	if len(r.Usage) > 0 && json.Unmarshal(r.Usage, &usage) == nil {
		c.usage = usage
	}
	for m := range r.ModelUsage {
		if c.model == "" || len(m) > len(c.model) { // the main model; the small one is usually a prefix-free other name
			c.model = m
		}
	}
	return c, true
}
