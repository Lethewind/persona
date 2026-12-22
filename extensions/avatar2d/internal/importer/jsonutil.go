// Package importer builds rig2d-pack v1 character packs from loose PNG
// sprites and a RECTS.json layout file. See PACK_FORMAT.md sections
// 10.3 (full-canvas layers), 10.5 (derived rig) and 10.7 (preview sheet).
package importer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
)

// Doc is the JSON object type used throughout the pack document.
type Doc = rig.Doc

// ImportError is any import problem. Its message is the one line printed
// before the CLI exits non-zero.
type ImportError struct{ msg string }

func (e *ImportError) Error() string { return e.msg }

func impFail(format string, args ...any) error {
	return &ImportError{msg: fmt.Sprintf(format, args...)}
}

var (
	impNameRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)
	impVariantRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	impReservedRE = regexp.MustCompile(`^(iris|clip|over)(_.*)?$`)
	impSafeOutRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*(/[A-Za-z0-9][A-Za-z0-9_.-]*)*\.png$`)
	impIntLitRE   = regexp.MustCompile(`^-?[0-9]+$`)
)

const impLayerSizeTolerance = 2

// impIsExtensionKey reports keys starting with "_" or "x-", which are
// comments/extensions ignored like in pack.json.
func impIsExtensionKey(key string) bool {
	return strings.HasPrefix(key, "_") || strings.HasPrefix(key, "x-")
}

// impShow renders a short JSON rendering of a RECTS.json value for errors.
func impShow(v any) string {
	text, err := impMarshalFlat(v)
	if err != nil {
		text = fmt.Sprintf("%v", v)
	}
	if utf8.RuneCountInString(text) <= 60 {
		return text
	}
	r := []rune(text)
	return string(r[:57]) + "..."
}

// impReadJSON reads a UTF-8 JSON object. Numbers are kept as json.Number so
// integer literals stay distinguishable from floats (the Python importer
// rejects e.g. 1.0 where an integer rect component is required).
func impReadJSON(path, what string) (Doc, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, impFail("%s: cannot read %s (%s)", path, what, impOSErrText(err))
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc Doc
	if err := dec.Decode(&doc); err != nil {
		return nil, impFail("%s: invalid JSON in %s: %s", path, what, impOneLine(err.Error()))
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, impFail("%s: invalid JSON in %s: trailing data after the object", path, what)
	}
	if doc == nil {
		return nil, impFail("%s: %s must be a JSON object", path, what)
	}
	return doc, nil
}

func impOSErrText(err error) string {
	if pe, ok := err.(*os.PathError); ok && pe.Err != nil {
		return pe.Err.Error()
	}
	return err.Error()
}

func impOneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// impObj validates a JSON object with a fixed key set; unknown keys are
// errors so typos do not pass silently. Extension keys are allowed.
func impObj(v any, field string, keys ...string) (Doc, error) {
	m, ok := v.(Doc)
	if !ok {
		return nil, impFail("RECTS.json: %s: expected an object, got %s", field, impShow(v))
	}
	allowed := map[string]bool{}
	for _, k := range keys {
		allowed[k] = true
	}
	for k := range m {
		if !allowed[k] && !impIsExtensionKey(k) {
			return nil, impFail("RECTS.json: %s: unknown key %q (expected one of %s)",
				field, k, strings.Join(keys, ", "))
		}
	}
	return m, nil
}

// impFile is a file name given in RECTS.json: a non-empty string.
func impFile(v any, field string) (string, error) {
	s, ok := v.(string)
	if !ok || s == "" {
		return "", impFail("RECTS.json: %s: expected a file name (a string), got %s", field, impShow(v))
	}
	return s, nil
}

// impInt extracts an integer that was written as an integer JSON literal.
func impInt(v any) (int, bool) {
	switch n := v.(type) {
	case json.Number:
		if !impIntLitRE.MatchString(n.String()) {
			return 0, false
		}
		i, err := strconv.Atoi(n.String())
		if err != nil {
			return 0, false
		}
		return i, true
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if n == math.Trunc(n) {
			return int(n), true
		}
	}
	return 0, false
}

// impFloat extracts a finite number from any JSON numeric representation.
func impFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

// impRect validates [x, y, w, h] integer components inside the canvas.
func impRect(v any, field string, w, h int) ([4]int, error) {
	arr, ok := v.([]any)
	bad := func() ([4]int, error) {
		return [4]int{}, impFail("RECTS.json: %s: expected [x, y, w, h] (integers) inside the %dx%d canvas, got %s",
			field, w, h, impShow(v))
	}
	if !ok || len(arr) != 4 {
		return bad()
	}
	r := [4]int{}
	for i := 0; i < 4; i++ {
		n, ok := impInt(arr[i])
		if !ok {
			return bad()
		}
		r[i] = n
	}
	x, y, rw, rh := r[0], r[1], r[2], r[3]
	if rw < 1 || rh < 1 || x < 0 || y < 0 || x+rw > w || y+rh > h {
		return bad()
	}
	return r, nil
}

// impFiles merges an explicit {name: file} map over discovered files;
// explicit entries win.
func impFiles(spec any, field string, discovered map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range discovered {
		out[k] = v
	}
	if spec == nil {
		return out, nil
	}
	m, ok := spec.(Doc)
	if !ok {
		return nil, impFail("RECTS.json: %s: expected an object {name: file}, got %s", field, impShow(spec))
	}
	for name, rel := range m {
		if impIsExtensionKey(name) {
			continue
		}
		if !impNameRE.MatchString(name) {
			return nil, impFail("RECTS.json: %s: expected names matching %s, got %q", field, impNameRE.String(), name)
		}
		s, err := impFile(rel, field+"."+name)
		if err != nil {
			return nil, err
		}
		out[name] = s
	}
	return out, nil
}

// impSortedKeys returns the keys of a map in sorted order (deterministic
// output and sheet layout).
func impSortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
