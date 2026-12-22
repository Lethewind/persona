// Package settingshape keeps persisted JSON settings values readable and writable across releases: a build that reads
// a value and writes it back keeps the object members its struct does not declare, instead of dropping them.
//
//persona:layer library
package settingshape

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Preserving wraps a settings value of struct type T. Object members of the stored JSON that T does not declare are
// kept verbatim and written back on every encode, so a newer build's fields survive a read-modify-write by this one.
// The declared members behave exactly as they do with T alone. A value that is not a JSON object carries nothing.
type Preserving[T any] struct {
	value   T
	unknown map[string]json.RawMessage
}

// Value returns the declared value.
func (p Preserving[T]) Value() T { return p.value }

// With returns a copy holding v in place of Value, with the same unknown members.
func (p Preserving[T]) With(v T) Preserving[T] {
	return Preserving[T]{value: v, unknown: p.unknown}
}

// UnknownNames lists the member names kept, sorted.
func (p Preserving[T]) UnknownNames() []string {
	names := make([]string, 0, len(p.unknown))
	for k := range p.unknown {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

// UnmarshalJSON decodes data into the value and keeps the members Value does not declare.
func (p *Preserving[T]) UnmarshalJSON(data []byte) error {
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	p.value = v
	p.unknown = nil
	if !isObject(data) {
		return nil
	}
	st, ok := structType(reflect.TypeFor[T]())
	if !ok {
		return nil
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	declared := declaredNames(st)
	for k, raw := range members {
		if !slices.ContainsFunc(declared, func(d string) bool { return strings.EqualFold(d, k) }) {
			if p.unknown == nil {
				p.unknown = map[string]json.RawMessage{}
			}
			p.unknown[k] = raw
		}
	}
	return nil
}

// MarshalJSON encodes value and writes the kept members back next to the declared ones.
func (p Preserving[T]) MarshalJSON() ([]byte, error) {
	base, err := json.Marshal(p.value)
	if err != nil {
		return nil, err
	}
	if len(p.unknown) == 0 || !isObject(base) {
		return base, nil
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(base, &members); err != nil {
		return nil, err
	}
	for k, raw := range p.unknown {
		if _, ok := members[k]; !ok {
			members[k] = raw
		}
	}
	return json.Marshal(members)
}

// CheckRoundTrip is the contract check for a registered settings key. fixture is a golden JSON value of T. It must
// decode into Preserving[T] and encode back to the same JSON; a member T does not declare, added to the fixture, must
// survive the same round trip; and the encoded value must still decode into plain T. It returns nil when all hold.
func CheckRoundTrip[T any](fixture []byte) error {
	if err := roundTripKeeps[T](fixture); err != nil {
		return fmt.Errorf("fixture: %w", err)
	}
	future, err := addMember(fixture, "settingshape_future_member", json.RawMessage(`{"kept":[1,2,3]}`))
	if err != nil {
		return err
	}
	if err := roundTripKeeps[T](future); err != nil {
		return fmt.Errorf("fixture with an undeclared member: %w", err)
	}
	return nil
}

func roundTripKeeps[T any](data []byte) error {
	var p Preserving[T]
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	out, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	if !sameJSON(data, out) {
		return fmt.Errorf("round trip changed the value:\n want %s\n  got %s", compact(data), compact(out))
	}
	var plain T
	if err := json.Unmarshal(out, &plain); err != nil {
		return fmt.Errorf("plain %T cannot decode its own encoding: %w", plain, err)
	}
	return nil
}

func addMember(data []byte, name string, raw json.RawMessage) ([]byte, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil || members == nil {
		return nil, fmt.Errorf("fixture is not a JSON object: %v", err)
	}
	members[name] = raw
	return json.Marshal(members)
}

// structType unwraps pointer indirections and reports whether the underlying type is a struct.
func structType(t reflect.Type) (reflect.Type, bool) {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil, false
	}
	return t, true
}

// declaredNames lists the JSON member names of struct type t, promoting the fields of embedded structs as encoding/json does.
func declaredNames(t reflect.Type) []string {
	st, ok := structType(t)
	if !ok {
		return nil
	}
	return declaredNamesSeen(st, map[reflect.Type]bool{})
}

func declaredNamesSeen(t reflect.Type, seen map[reflect.Type]bool) []string {
	if seen[t] {
		return nil
	}
	seen[t] = true
	var names []string
	for i := range t.NumField() {
		f := t.Field(i)
		raw := f.Tag.Get("json")
		if raw == "-" { // skipped; "-," would name the member "-"
			continue
		}
		tag := strings.Split(raw, ",")[0]
		if f.Anonymous && tag == "" {
			if inner, ok := structType(f.Type); ok {
				names = append(names, declaredNamesSeen(inner, seen)...)
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if tag == "" {
			tag = f.Name
		}
		names = append(names, tag)
	}
	return names
}

func isObject(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	return len(trimmed) > 0 && trimmed[0] == '{'
}

func sameJSON(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func compact(data []byte) string {
	var buf bytes.Buffer
	if json.Compact(&buf, data) != nil {
		return string(data)
	}
	return buf.String()
}
