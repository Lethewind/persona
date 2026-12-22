// Package promptcontent reads the shared leading context envelope used by composers and headless turns.
package promptcontent

import (
	"encoding/xml"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
)

func leadingEnvelopeBlocks(text string) ([]compat.ContextBlock, int) {
	blocks, _ := compat.FindLeadingContextBlocks(text)
	pos := 0
	count := 0
	for _, blk := range blocks {
		if pos > 0 && strings.Count(text[pos:blk.Start()], "\n") >= 2 {
			break
		}
		count++
		pos = blk.End()
	}
	return blocks[:count], pos
}

// Split returns the scheduled picker envelope. A blank line ends the selections and begins literal prose.
func Split(text string) (prefix, body string) {
	_, pos := leadingEnvelopeBlocks(text)
	return text[:pos], text[pos:]
}

type File struct{ Path, Machine, Cwd, Launcher, Runtime string }

var ErrFile = errors.New("selected file is unavailable or its execution environment changed; remove it and select it again")

func isTagSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

func isAttrNameDelim(b byte) bool {
	return isTagSpace(b) || b == '=' || b == '/' || b == '"' || b == '\''
}

// hasMalformedFileKind scans an attribute list that failed xml.Decoder in O(|tag|) time
// and reports whether it contains a kind attribute whose value is "file" (quoted, unquoted,
// or inside an unclosed quote), without matching "file" inside another attribute's value.
func hasMalformedFileKind(tag string) bool {
	i, n := 0, len(tag)
	for i < n {
		for i < n && (isTagSpace(tag[i]) || tag[i] == '/') {
			i++
		}
		if i >= n {
			break
		}
		if tag[i] == '=' || tag[i] == '"' || tag[i] == '\'' {
			i++
			continue
		}
		nameStart := i
		for i < n && !isAttrNameDelim(tag[i]) {
			i++
		}
		name := tag[nameStart:i]
		if idx := strings.LastIndexByte(name, ':'); idx >= 0 {
			name = name[idx+1:]
		}
		j := i
		for j < n && isTagSpace(tag[j]) {
			j++
		}
		if j >= n || tag[j] != '=' {
			i = j
			continue
		}
		i = j + 1
		for i < n && isTagSpace(tag[i]) {
			i++
		}
		if i >= n {
			break
		}
		var val string
		quoted := false
		unclosed := false
		if tag[i] == '"' || tag[i] == '\'' {
			quoted = true
			q := tag[i]
			i++
			valStart := i
			for i < n && tag[i] != q {
				i++
			}
			val = tag[valStart:i]
			if i < n {
				i++
			} else {
				unclosed = true
			}
		} else {
			valStart := i
			for i < n && !isTagSpace(tag[i]) && tag[i] != '/' && tag[i] != '"' && tag[i] != '\'' && tag[i] != '=' {
				i++
			}
			k := i
			for k < n && isTagSpace(tag[k]) {
				k++
			}
			if k < n && tag[k] == '=' {
				i = valStart
				continue
			}
			val = tag[valStart:i]
		}
		if strings.EqualFold(name, "kind") {
			if strings.EqualFold(val, "file") {
				return true
			}
			if unclosed || (quoted && (strings.Contains(val, "=") || (i < n && !isTagSpace(tag[i]) && tag[i] != '/'))) {
				tok := val
				if k := strings.IndexAny(tok, " \t\n\r\f/'\""); k >= 0 {
					tok = tok[:k]
				}
				if strings.EqualFold(tok, "file") {
					return true
				}
			}
		}
	}
	return false
}

// Files recognizes explicit file selections only. Display text never supplies executable paths.
func Files(text string) ([]File, error) {
	var out []File
	blocks, _ := leadingEnvelopeBlocks(text)
	for _, blk := range blocks {
		tag := blk.Attrs()
		token, err := xml.NewDecoder(strings.NewReader("<context" + tag + "/>")).Token()
		if err != nil {
			if hasMalformedFileKind(tag) {
				return nil, ErrFile
			}
			continue
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		file := false
		for _, a := range start.Attr {
			file = file || strings.EqualFold(a.Name.Local, "kind") && strings.EqualFold(a.Value, "file")
		}
		if !file {
			continue
		}
		attrs := map[string]string{}
		for _, a := range start.Attr {
			if _, dup := attrs[a.Name.Local]; dup || a.Name.Space != "" {
				return nil, ErrFile
			}
			switch a.Name.Local {
			case "kind", "title", "url", "path", "machine", "cwd", "launcher", "runtime":
			default:
				return nil, ErrFile
			}
			if strings.ContainsAny(a.Value, "\x00\r\n") || len(a.Value) > 8192 {
				return nil, ErrFile
			}
			attrs[a.Name.Local] = a.Value
		}
		if attrs["kind"] != "file" || attrs["path"] == "" || attrs["machine"] == "" || attrs["cwd"] == "" || attrs["launcher"] == "" || len(out) >= 16 {
			return nil, ErrFile
		}
		out = append(out, File{attrs["path"], attrs["machine"], attrs["cwd"], attrs["launcher"], attrs["runtime"]})
	}
	return out, nil
}
