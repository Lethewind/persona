package shellcmd

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// StaticAssign puts a into dst when it is a plain NAME=value without anything the shell would expand.
func StaticAssign(dst map[string]string, a *syntax.Assign) bool {
	if a == nil || a.Name == nil || a.Name.Value == "" || a.Naked || a.Append || a.Index != nil || a.Array != nil {
		return false
	}
	if a.Value == nil {
		dst[a.Name.Value] = ""
		return true
	}
	val, ok := StaticWord(a.Value)
	if !ok {
		return false
	}
	dst[a.Name.Value] = val
	return true
}

// StaticWord is what word stands for when the shell expands nothing in it.
func StaticWord(word *syntax.Word) (string, bool) {
	if word == nil {
		return "", false
	}
	var b strings.Builder
	for _, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if strings.ContainsAny(p.Value, "$`") {
				return "", false
			}
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			if p.Dollar {
				return "", false
			}
			for _, sub := range p.Parts {
				lit, ok := sub.(*syntax.Lit)
				if !ok {
					return "", false
				}
				b.WriteString(lit.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}
