package shellread

import (
	"strings"
	"unicode/utf8"
)

const (
	maxJqFilterBytes = 8192
	maxJqFilterDepth = 32
)

// jqBlockedIdents lists jq/yq primitives that access external files, modules,
// or process environment variables. Field accesses (`.env`, `.load`) and object
// literal keys (`{env: .a}`) remain permitted.
var jqBlockedIdents = map[string]bool{
	"import":   true,
	"include":  true,
	"module":   true,
	"env":      true,
	"strenv":   true,
	"envsubst": true,
	"load":     true,
	"eval":     true,
}

func isJqIdentStart(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_'
}

func isJqIdentPart(b byte) bool {
	return isJqIdentStart(b) || (b >= '0' && b <= '9')
}

// isSafeJqFilterExpr validates a read-only jq/yq filter expression.
// It allows rich everyday query syntax (if/then/elif/else/end, arithmetic,
// recursive descent `..`, string interpolation `\(...)`, try/catch, variables,
// reduce/foreach/def, and multiline filters up to maxJqFilterBytes) while
// blocking module loading (`import`/`include`/`module`/`::`), environment
// lookups (`env`/`$ENV`/`strenv`/`envsubst`), yq file loading (`load`/`eval`),
// NUL bytes, unbalanced delimiters, and accidental bare filename arguments.
func isSafeJqFilterExpr(expr string) bool {
	expr = strings.TrimSpace(expr)
	if expr == "" || len(expr) > maxJqFilterBytes || !utf8.ValidString(expr) {
		return false
	}
	if strings.ContainsRune(expr, 0) {
		return false
	}
	return scanJqSegment(expr, 0, len(expr), 0)
}

// isSafeYqFilterExpr additionally rejects update/assignment operators on yq queries.
func isSafeYqFilterExpr(expr string) bool {
	if !isSafeJqFilterExpr(expr) {
		return false
	}
	inStr := false
	for i := 0; i < len(expr); i++ {
		b := expr[i]
		if inStr {
			if b == '\\' && i+1 < len(expr) {
				i++
				continue
			}
			if b == '"' {
				inStr = false
			}
			continue
		}
		if b == '"' {
			inStr = true
			continue
		}
		if b == '#' {
			for i < len(expr) && expr[i] != '\n' {
				i++
			}
			continue
		}
		if b == '=' {
			prev := byte(0)
			if i > 0 {
				prev = expr[i-1]
			}
			next := byte(0)
			if i+1 < len(expr) {
				next = expr[i+1]
			}
			// Allow ==, !=, <=, >=; reject =, |=, //=, +=, -=, *=, /=, %=.
			if next == '=' {
				i++
				continue
			}
			if prev == '!' || prev == '<' || prev == '>' {
				continue
			}
			return false
		}
	}
	return true
}

func scanJqSegment(s string, start, end, depth int) bool {
	if depth > maxJqFilterDepth {
		return false
	}
	var stack []byte
	var prevKind byte // 0=none, '.'=dot, '$'=var, 'f'=field, 'i'=bare ident, 'o'=other
	hasToken := false
	for i := start; i < end; {
		b := s[i]
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			prevKind = 'o'
			i++
			continue
		}
		if b == '#' {
			for i < end && s[i] != '\n' {
				i++
			}
			prevKind = 'o'
			continue
		}
		if b < 0x20 || b == 0x7f {
			return false
		}
		hasToken = true
		switch {
		case b == '"':
			i++
			closed := false
			for i < end {
				c := s[i]
				if c == '\\' {
					if i+1 >= end {
						return false
					}
					if s[i+1] == '(' {
						// String interpolation `\(expr)`: validate inner expression recursively.
						innerStart := i + 2
						innerEnd, ok := findMatchingJqParen(s, innerStart, end)
						if !ok || !scanJqSegment(s, innerStart, innerEnd, depth+1) {
							return false
						}
						i = innerEnd + 1
						continue
					}
					i += 2
					continue
				}
				if c == '"' {
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return false
			}
			prevKind = 'o'
		case b == '\'' || b == '`':
			return false
		case b == ':':
			if i+1 < end && s[i+1] == ':' {
				return false // reject `mod::fn`
			}
			i++
			prevKind = 'o'
		case b == '$':
			i++
			if i >= end || !isJqIdentStart(s[i]) {
				return false
			}
			idStart := i
			for i < end && isJqIdentPart(s[i]) {
				i++
			}
			if s[idStart:i] == "ENV" {
				return false
			}
			prevKind = '$'
		case b == '.':
			if i+1 < end && s[i+1] == '.' {
				if i+2 < end && (s[i+2] == '.' || isJqIdentStart(s[i+2])) {
					return false // reject `...` and `.a..b`
				}
				i += 2
				prevKind = 'o'
				continue
			}
			// Reject bare `<ident>.<ident>` (accidental filename like `keys.json` or `file.json`).
			if prevKind == 'i' {
				return false
			}
			i++
			prevKind = '.'
		case isJqIdentStart(b):
			idStart := i
			for i < end && isJqIdentPart(s[i]) {
				i++
			}
			ident := s[idStart:i]
			isField := prevKind == '.'
			// Check whether ident is an object literal key (`{env: ...}`).
			nextNonWS := i
			for nextNonWS < end && (s[nextNonWS] == ' ' || s[nextNonWS] == '\t') {
				nextNonWS++
			}
			isObjKey := nextNonWS < end && s[nextNonWS] == ':' && !(nextNonWS+1 < end && s[nextNonWS+1] == ':')
			if !isField && !isObjKey && jqBlockedIdents[ident] {
				return false
			}
			// Reject bare filename-like `<ident>.<ident>` when not a field access.
			if !isField && prevKind != '$' && i < end && s[i] == '.' && i+1 < end && isJqIdentStart(s[i+1]) {
				return false
			}
			if isField {
				prevKind = 'f'
			} else {
				prevKind = 'i'
			}
		case b == '(' || b == '[' || b == '{':
			if depth+len(stack)+1 > maxJqFilterDepth {
				return false
			}
			stack = append(stack, b)
			i++
			prevKind = 'o'
		case b == ')' || b == ']' || b == '}':
			if len(stack) == 0 {
				return false
			}
			open := stack[len(stack)-1]
			if (b == ')' && open != '(') || (b == ']' && open != '[') || (b == '}' && open != '{') {
				return false
			}
			stack = stack[:len(stack)-1]
			i++
			prevKind = 'o'
		default:
			i++
			prevKind = 'o'
		}
	}
	return hasToken && len(stack) == 0
}

func findMatchingJqParen(s string, start, end int) (int, bool) {
	depth := 1
	for i := start; i < end; i++ {
		switch s[i] {
		case '"':
			i++
			for i < end {
				if s[i] == '\\' {
					if i+1 >= end {
						return 0, false
					}
					if s[i+1] == '(' {
						innerEnd, ok := findMatchingJqParen(s, i+2, end)
						if !ok {
							return 0, false
						}
						i = innerEnd + 1
						continue
					}
					i += 2
					continue
				}
				if s[i] == '"' {
					break
				}
				i++
			}
			if i >= end {
				return 0, false
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}
