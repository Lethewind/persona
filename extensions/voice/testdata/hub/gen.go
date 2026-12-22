//go:build ignore

// Command gen writes the hub fixtures TestHubTypesDecodeHubFixtures decodes: one value of each hub type the voice
// program reads (a session, a transcript line, a card, a computer), every field set by reflection, encoded by the
// hub's own types (server/internal/proto, their MarshalJSON included). It runs inside a checkout of
// github.com/nwverse/persona, from tools/portcheck/hub-fixtures.sh, never in this module.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func main() {
	out := os.Args[1]
	for name, v := range map[string]any{
		"session":     &proto.Session{},
		"item":        &proto.Item{},
		"interaction": &proto.Interaction{},
		"machine":     &proto.Machine{},
	} {
		fill(reflect.ValueOf(v).Elem(), name, 0)
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			panic(fmt.Sprintf("%s: %v", name, err))
		}
		if err := os.WriteFile(filepath.Join(out, name+".json"), append(b, '\n'), 0o644); err != nil {
			panic(err)
		}
	}
}

var at = time.Date(2026, 11, 28, 16, 13, 0, 0, time.UTC)

// fill sets every settable field of v to a value of its own (path names it), ten levels deep.
func fill(v reflect.Value, path string, depth int) {
	if depth > 9 {
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(at.Add(time.Duration(len(path)) * time.Second)))
			return
		}
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if !f.IsExported() || f.Tag.Get("json") == "-" {
				continue
			}
			fill(v.Field(i), path+"."+f.Name, depth+1)
		}
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		fill(v.Elem(), path, depth+1)
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			if v.Type().Name() != "" { // json.RawMessage, jsontext.Value: JSON of its own
				v.SetBytes([]byte(fmt.Sprintf("%q", path)))
			} else {
				v.SetBytes([]byte(path))
			}
			return
		}
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fill(s.Index(0), path+"[0]", depth+1)
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		k := reflect.New(v.Type().Key()).Elem()
		fill(k, path+".key", depth+1)
		e := reflect.New(v.Type().Elem()).Elem()
		fill(e, path+".value", depth+1)
		m.SetMapIndex(k, e)
		v.Set(m)
	case reflect.String:
		v.SetString(path)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(int64(len(path) % 100))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(len(path) % 100))
	case reflect.Float32, reflect.Float64:
		v.SetFloat(float64(len(path)%100) + 0.5)
	case reflect.Interface:
		if v.NumMethod() == 0 {
			v.Set(reflect.ValueOf(path))
		}
	}
}
