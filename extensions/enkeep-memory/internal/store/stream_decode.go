package store

import (
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// decodeStateStream decodes a state.json object into st as json.Unmarshal would, without holding the whole document:
// json.Decoder.Decode buffers a complete value before decoding it, so one Decode of state.json keeps the file's
// bytes beside the state being built. Here the top-level object is walked token by token, every field is decoded on
// its own, and the two large maps (entries, digests) one element at a time, so the buffer never holds more than one
// element. Unknown keys are skipped and a duplicate key decodes into the same field again, as with json.Unmarshal.
func decodeStateStream(r io.Reader, st *State) error {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return nil // a null document leaves the state as it is
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("state.json: expected an object, found %v", tok)
	}
	idx := stateFields()
	v := reflect.ValueOf(st).Elem()
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := kt.(string)
		switch key {
		case "entries":
			coldPool := make(stringPool, 2048)
			if err := decodeMapStream(dec, &st.Entries, func() *entry.Entry { return nil }, func(e *entry.Entry) {
				internEntryWithPool(e, coldPool)
			}); err != nil {
				return fmt.Errorf("state.json entries: %w", err)
			}
			continue
		case "digests":
			if err := decodeMapStream(dec, &st.Digests, func() *Digest { return nil }, internDigest); err != nil {
				return fmt.Errorf("state.json digests: %w", err)
			}
			continue
		case "done":
			if err := decodeMapStream(dec, &st.Done, func() *Done { return nil }, internDone); err != nil {
				return fmt.Errorf("state.json done: %w", err)
			}
			continue
		case splitCoreMarkKey:
			// The split layout's mark (state_split.go): kept off the exported fields, never re-encoded by legacy saves.
			var m splitCoreMark
			if err := dec.Decode(&m); err != nil {
				return fmt.Errorf("state.json %s: %w", splitCoreMarkKey, err)
			}
			st.splitMark = &m
			continue
		}
		i, ok := idx.exact[key]
		if !ok {
			i, ok = idx.fold(key)
		}
		if !ok {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return err
			}
			continue
		}
		if err := dec.Decode(v.Field(i).Addr().Interface()); err != nil {
			return fmt.Errorf("state.json %s: %w", key, err)
		}
	}
	_, err = dec.Token() // the closing brace
	return err
}

// decodeMapStream decodes a JSON object (or null) into *m one value at a time: the map is made when the object
// starts, as json.Unmarshal makes it, and null sets it to nil. intern, when set, is called on every value as soon as it
// is decoded (InternStrings does the same later, idempotently): the decoder's string and slice copies a value drops
// then die while the map is still filling, so the allocator reuses their room for the next values instead of leaving
// holes between the ones kept.
func decodeMapStream[V any](dec *json.Decoder, m *map[string]V, zero func() V, intern func(V)) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		*m = nil
		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("expected an object, found %v", tok)
	}
	if *m == nil {
		*m = map[string]V{}
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := kt.(string)
		val := zero()
		if err := dec.Decode(&val); err != nil {
			return err
		}
		if intern != nil {
			intern(val)
		}
		(*m)[key] = val
	}
	_, err = dec.Token()
	return err
}

type stateFieldIndex struct {
	exact map[string]int
	names []string
	pos   []int
}

// fold matches a key case-insensitively, as json.Unmarshal does when no field has the exact name.
func (x *stateFieldIndex) fold(key string) (int, bool) {
	for j, n := range x.names {
		if strings.EqualFold(n, key) {
			return x.pos[j], true
		}
	}
	return 0, false
}

var stateFieldsOnce = sync.OnceValue(func() *stateFieldIndex {
	x := &stateFieldIndex{exact: map[string]int{}}
	t := reflect.TypeOf(State{})
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() || f.Anonymous {
			continue
		}
		name := f.Name
		if tag := f.Tag.Get("json"); tag != "" {
			if n := strings.Split(tag, ",")[0]; n == "-" {
				continue
			} else if n != "" {
				name = n
			}
		}
		x.exact[name] = i
		x.names = append(x.names, name)
		x.pos = append(x.pos, i)
	}
	return x
})

func stateFields() *stateFieldIndex { return stateFieldsOnce() }
