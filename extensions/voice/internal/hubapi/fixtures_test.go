package hubapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The hub's types here are a copy cut down to the fields the voice program reads (port.json changed_decls, "trim"),
// decoded with encoding/json alone (the hub's own decoders, for its wire's compatibility keys, are left out). The
// fixtures are those types as the hub encodes them, every field set (testdata/hub, written by
// tools/portcheck/hub-fixtures.sh with the hub's server/internal/proto): every field of the copy must come out set,
// so a field the hub renamed, moved or writes another way fails here, not in a call.
func TestHubTypesDecodeHubFixtures(t *testing.T) {
	for name, v := range map[string]any{
		"session":     &Session{},
		"item":        &Item{},
		"interaction": &Interaction{},
		"machine":     &Machine{},
	} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "hub", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, v); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, path := range unset(reflect.ValueOf(v).Elem(), name) {
			t.Errorf("%s: not decoded from what the hub writes", path)
		}
	}
}

// unset are the fields of v (by path) left zero: a struct's fields, a pointer's and a slice's first element.
func unset(v reflect.Value, path string) []string {
	switch v.Kind() {
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			if v.Interface().(time.Time).IsZero() {
				return []string{path}
			}
			return nil
		}
		var out []string
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if !f.IsExported() || strings.Split(f.Tag.Get("json"), ",")[0] == "-" {
				continue
			}
			out = append(out, unset(v.Field(i), path+"."+f.Name)...)
		}
		return out
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return []string{path}
		}
		if v.Kind() == reflect.Pointer {
			return unset(v.Elem(), path)
		}
		return nil
	case reflect.Slice, reflect.Map:
		if v.Len() == 0 {
			return []string{path}
		}
		if v.Kind() == reflect.Slice && v.Type().Elem().Kind() != reflect.Uint8 {
			return unset(v.Index(0), path+"[0]")
		}
		return nil
	}
	if v.IsZero() {
		return []string{path}
	}
	return nil
}
