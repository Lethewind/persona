package usageparse

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

// Claude Code transcript lines carry their request's usage in message.usage. This adapter turns the wire lines into
// the core tokenuse model, using the zero-allocation SWAR scanner first and encoding/json as the slow fallback.

var (
	usageMark     = []byte(`"usage"`)
	assistantMark = []byte(`"assistant"`)
)

// ClaudeReply reads a Claude Code transcript line as a reply's: its time, request id, model and usage. ok is false for
// any other line and for a reply that counts none (tokenuse.ClaudeTokens). Sidechain lines read like any other.
func claudeReply(line []byte) (ts time.Time, id, model string, t tokenuse.Tokens, fast, ok bool) {
	if !bytes.Contains(line, usageMark) || !bytes.Contains(line, assistantMark) {
		return time.Time{}, "", "", tokenuse.NewTokens(), false, false
	}
	if ts, id, model, t, fast, ok, handled := claudeReplyFast(line); handled {
		return ts, id, model, t, fast, ok
	}
	return claudeReplySlow(line)
}

func claudeReplySlow(line []byte) (ts time.Time, id, model string, t tokenuse.Tokens, fast, ok bool) {
	var e struct {
		Type      string    `json:"type"`
		Timestamp time.Time `json:"timestamp"`
		APIError  bool      `json:"isApiErrorMessage"`
		Message   *struct {
			ID    string                `json:"id"`
			Model string                `json:"model"`
			Usage *tokenuse.ClaudeUsage `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &e) != nil || e.Type != "assistant" || e.Message == nil {
		return time.Time{}, "", "", tokenuse.NewTokens(), false, false
	}
	t, fast, ok = tokenuse.ClaudeTokens(e.Message.Model, e.Message.Usage, e.APIError)
	return e.Timestamp, e.Message.ID, e.Message.Model, t, fast, ok
}

func claudeReplyFast(line []byte) (ts time.Time, id, model string, t tokenuse.Tokens, fast, ok, handled bool) {
	i, okObj := jsonEnterObject(line, 0)
	if !okObj {
		return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
	}
	var (
		typeRaw  []byte
		apiError bool
		hasMsg   bool
		idRaw    []byte
		modelRaw []byte
		hasUsage bool
		usage    tokenuse.ClaudeUsage
		hasCC    bool
		cc1h     int64
		speedRaw []byte
	)
	first := true
	for {
		key, next, more, okKey := jsonNextKey(line, i, &first)
		if !okKey {
			return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
		}
		i = next
		if !more {
			break
		}
		switch string(key) {
		case "type":
			raw, n, isNull, okRead := jsonReadPlainString(line, i)
			if !okRead {
				return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
			}
			i = n
			if !isNull {
				typeRaw = raw
			}
		case "timestamp":
			raw, n, isNull, okRead := jsonReadPlainString(line, i)
			if !okRead {
				return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
			}
			i = n
			if isNull {
				ts = time.Time{}
			} else {
				parsed, okTS := parseRFC3339Fast(raw)
				if !okTS {
					return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
				}
				ts = parsed
			}
		case "isApiErrorMessage":
			v, n, isNull, okRead := jsonReadBool(line, i)
			if !okRead {
				return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
			}
			i = n
			if !isNull {
				apiError = v
			}
		case "message":
			if n, isNull := jsonIsNullAt(line, i); isNull {
				i = n
				hasMsg, hasUsage, hasCC = false, false, false
				idRaw, modelRaw, speedRaw = nil, nil, nil
				usage, cc1h = tokenuse.NewClaudeUsage(), 0
				continue
			}
			var okMsg bool
			i, okMsg = jsonEnterObject(line, i)
			if !okMsg {
				return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
			}
			hasMsg = true
			mFirst := true
			for {
				mk, mn, mMore, okMK := jsonNextKey(line, i, &mFirst)
				if !okMK {
					return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
				}
				i = mn
				if !mMore {
					break
				}
				switch string(mk) {
				case "id":
					raw, n, isNull, okRead := jsonReadPlainString(line, i)
					if !okRead {
						return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
					}
					i = n
					if !isNull {
						idRaw = raw
					}
				case "model":
					raw, n, isNull, okRead := jsonReadPlainString(line, i)
					if !okRead {
						return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
					}
					i = n
					if !isNull {
						modelRaw = raw
					}
				case "usage":
					if n, isNull := jsonIsNullAt(line, i); isNull {
						i = n
						hasUsage, hasCC = false, false
						usage, cc1h, speedRaw = tokenuse.NewClaudeUsage(), 0, nil
						continue
					}
					n, okU := scanClaudeUsage(line, i, &usage, &hasCC, &cc1h, &speedRaw)
					if !okU {
						return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
					}
					i = n
					hasUsage = true
				default:
					n, okSkip := jsonSkipValue(line, i)
					if !okSkip {
						return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
					}
					i = n
				}
			}
		default:
			n, okSkip := jsonSkipValue(line, i)
			if !okSkip {
				return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
			}
			i = n
		}
	}
	if !jsonFinish(line, i) {
		return time.Time{}, "", "", tokenuse.NewTokens(), false, false, false
	}
	if string(typeRaw) != "assistant" || !hasMsg {
		return time.Time{}, "", "", tokenuse.NewTokens(), false, false, true
	}
	if !hasUsage || apiError || string(modelRaw) == "<synthetic>" {
		return ts, string(idRaw), string(modelRaw), tokenuse.NewTokens(), false, false, true
	}
	t = tokenuse.NewTokens()
	t.Input = max(usage.InputTokens, 0)
	t.Output = max(usage.OutputTokens, 0)
	t.CacheRead = max(usage.CacheReadInputTokens, 0)
	t.CacheWrite = max(usage.CacheCreationInputTokens, 0)
	if hasCC {
		t.CacheWrite1h = max(cc1h, 0)
	}
	fast = string(speedRaw) == "fast"
	ok = t.Input > 0 || t.Output > 0 || t.CacheRead > 0 || t.CacheWrite > 0
	return ts, string(idRaw), string(modelRaw), t, fast, ok, true
}

func scanClaudeUsage(b []byte, i int, u *tokenuse.ClaudeUsage, hasCC *bool, cc1h *int64, speedRaw *[]byte) (int, bool) {
	var ok bool
	i, ok = jsonEnterObject(b, i)
	if !ok {
		return i, false
	}
	first := true
	for {
		key, next, more, okKey := jsonNextKey(b, i, &first)
		if !okKey {
			return next, false
		}
		i = next
		if !more {
			return i, true
		}
		switch string(key) {
		case "input_tokens":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				u.InputTokens = v
			}
		case "cache_read_input_tokens":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				u.CacheReadInputTokens = v
			}
		case "cache_creation_input_tokens":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				u.CacheCreationInputTokens = v
			}
		case "output_tokens":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				u.OutputTokens = v
			}
		case "speed":
			raw, n, isNull, okRead := jsonReadPlainString(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				*speedRaw = raw
			}
		case "cache_creation":
			if n, isNull := jsonIsNullAt(b, i); isNull {
				i = n
				*hasCC = false
				*cc1h = 0
				continue
			}
			i, ok = jsonEnterObject(b, i)
			if !ok {
				return i, false
			}
			*hasCC = true
			cFirst := true
			for {
				ck, cn, cMore, okCK := jsonNextKey(b, i, &cFirst)
				if !okCK {
					return cn, false
				}
				i = cn
				if !cMore {
					break
				}
				if string(ck) == "ephemeral_1h_input_tokens" {
					v, n, isNull, okRead := jsonReadInt64(b, i)
					if !okRead {
						return n, false
					}
					i = n
					if !isNull {
						*cc1h = v
					}
				} else {
					n, okSkip := jsonSkipValue(b, i)
					if !okSkip {
						return n, false
					}
					i = n
				}
			}
		default:
			n, okSkip := jsonSkipValue(b, i)
			if !okSkip {
				return n, false
			}
			i = n
		}
	}
}

// ClaudeParser reads a Claude Code transcript (a session's, a subagent's, a workflow agent's): a record for each reply
// line that adds to its request, the first of a request's with More false.
func ClaudeParser() tokenuse.Parser { return &claudeParser{} }

type claudeParser struct {
	req     tokenuse.Request
	counted bool // a record of req's was given: its later ones are More
}

func (p *claudeParser) Line(line []byte) (tokenuse.Record, bool) {
	if !bytes.Contains(line, usageMark) || !bytes.Contains(line, assistantMark) {
		return tokenuse.NewRecord(), false
	}
	ts, id, model, t, fast, ok := claudeReply(line)
	if !ok {
		return tokenuse.NewRecord(), false
	}
	if id == "" || id != p.req.ID() {
		p.counted = false
	}
	add, ok := p.req.Add(id, t)
	if !ok {
		return tokenuse.NewRecord(), false
	}
	r := tokenuse.NewRecord()
	r.TimeNanos = timeNanos(ts)
	r.Agent = tokenuse.Claude
	r.Model = model
	r.More = p.counted
	r.Fast = fast
	r.Tokens = add
	if id != "" {
		r.Key = "claude:" + id
	}
	p.counted = true
	return r, true
}
