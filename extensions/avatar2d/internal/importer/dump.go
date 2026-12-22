package importer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// impMarshalFlat renders a value as compact JSON with Python's default
// separators (", " and ": ") and without HTML escaping, so Chinese labels
// stay raw UTF-8.
func impMarshalFlat(v any) (string, error) {
	var b strings.Builder
	if err := impWriteFlat(&b, v); err != nil {
		return "", err
	}
	return b.String(), nil
}

func impWriteFlat(b *strings.Builder, v any) error {
	switch t := v.(type) {
	case Doc:
		b.WriteByte('{')
		keys := impSortedKeys(t)
		for i, k := range keys {
			if i > 0 {
				b.WriteString(", ")
			}
			keyBytes, err := json.Marshal(k)
			if err != nil {
				return err
			}
			b.Write(keyBytes)
			b.WriteString(": ")
			if err := impWriteFlat(b, t[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				b.WriteString(", ")
			}
			if err := impWriteFlat(b, e); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	default:
		data, err := impMarshalScalar(v)
		if err != nil {
			return err
		}
		b.Write(data)
	}
	return nil
}

func impMarshalScalar(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	// Encoder.Encode appends a newline.
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// impDumpJSON renders pack.json in the spirit of rig2d.pack.dump_json:
// containers expand with two-space indentation, while small nested values
// that fit on one line stay inline. Map keys are sorted for deterministic
// output. The returned text ends with a newline at indent 0.
func impDumpJSON(v any) string {
	return impDumpValue(v, 0) + "\n"
}

func impDumpValue(v any, indent int) string {
	switch t := v.(type) {
	case Doc:
		if len(t) == 0 {
			return "{}"
		}
		flat, _ := impMarshalFlat(t)
		if indent > 0 && utf8.RuneCountInString(flat)+2*indent <= 100 {
			return flat
		}
		pad := strings.Repeat("  ", indent)
		keys := impSortedKeys(t)
		lines := make([]string, 0, len(keys))
		for _, k := range keys {
			keyBytes, _ := json.Marshal(k)
			lines = append(lines, fmt.Sprintf("%s: %s", keyBytes, impDumpValue(t[k], indent+1)))
		}
		return "{\n" + pad + "  " + strings.Join(lines, ",\n"+pad+"  ") + "\n" + pad + "}"
	case []any:
		if len(t) == 0 {
			return "[]"
		}
		flat, _ := impMarshalFlat(t)
		if indent > 0 && utf8.RuneCountInString(flat)+2*indent <= 100 {
			return flat
		}
		pad := strings.Repeat("  ", indent)
		items := make([]string, len(t))
		for i, e := range t {
			items[i] = impDumpValue(e, indent+1)
		}
		return "[\n" + pad + "  " + strings.Join(items, ",\n"+pad+"  ") + "\n" + pad + "]"
	default:
		data, _ := impMarshalScalar(v)
		return string(data)
	}
}
