// Package inboxread owns the Inbox's read-only snapshot boundary (Phase 3 Track I1, #34262).
//
// Every Inbox read that leaves the book goes through this package's operations so the
// caller never receives a mutable *InboxItem, an internal slice/map or the book's lock.
// The kernel is a structural deep copy: an Inbox item's reachable graph is plain
// JSON-shaped data (strings, numbers, times, pointers, slices and maps of the strong
// wire/record types), so one recursive copy covers the item, its Agent, suggestions,
// attempts, chains, mutes, translations and nested wire records without a second
// hand-maintained copier that could miss a field.
//
// The package imports neither the assistant root nor the book: the root applies
// Clone to its own InboxItem type and keeps the lock-held query operations. Keeping
// the kernel here makes the ownership direction root -> inboxread and lets the
// copy rules be unit-tested without a Service.
//
//persona:layer library
package inboxread

import (
	"reflect"
	"sync"
)

// Clone returns a deep, fully independent copy of in. Scalar values are copied;
// pointers, interfaces, slices, arrays and maps are duplicated recursively, so
// mutating the result's reference fields never reaches the source. Unexported
// fields are copied as part of their struct value but are not rewritten through
// reflection; every field the Inbox snapshot exposes is exported, and the
// process-local unexported bookkeeping (attempt hashes, active flags) is stripped
// by the root's listed projection before a snapshot leaves the book. A nil
// pointer, map, slice or interface clones to the same nil kind.
func Clone[T any](in T) T {
	detach(reflect.ValueOf(&in).Elem())
	return in
}

// clonePlan is what a copy has to visit in the values of one type.
type clonePlan struct {
	refs   bool  // a plain assignment would leave memory shared that Clone promises to duplicate
	fields []int // a struct's exported fields for which refs holds
}

var clonePlans sync.Map // reflect.Type -> clonePlan, for structs and arrays

// planOf follows only what a value holds in place, so a recursive type ends at its first pointer, slice or map.
func planOf(t reflect.Type) clonePlan {
	switch t.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map:
		return clonePlan{refs: true}
	case reflect.Struct, reflect.Array:
	default:
		return clonePlan{}
	}
	if cached, ok := clonePlans.Load(t); ok {
		return cached.(clonePlan)
	}
	var p clonePlan
	if t.Kind() == reflect.Array {
		p.refs = planOf(t.Elem()).refs
	} else {
		for i := range t.NumField() {
			// An unexported field is left out: the whole-struct copy already holds its value.
			if f := t.Field(i); f.IsExported() && planOf(f.Type).refs {
				p.fields = append(p.fields, i)
			}
		}
		p.refs = len(p.fields) > 0
	}
	clonePlans.Store(t, p)
	return p
}

// detach gives v, a settable plain copy, its own copy of everything it still shares with its source, except through
// unexported fields.
func detach(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map:
		if !v.IsNil() {
			v.Set(deepCopy(v))
		}
	case reflect.Struct:
		for _, i := range planOf(v.Type()).fields {
			detach(v.Field(i))
		}
	case reflect.Array:
		if planOf(v.Type()).refs {
			for i := range v.Len() {
				detach(v.Index(i))
			}
		}
	}
}

// deepCopy returns an independent copy of v and only reads v, which may be the source's own memory.
func deepCopy(v reflect.Value) reflect.Value {
	t := v.Type()
	switch t.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		cp := reflect.New(t.Elem())
		cp.Elem().Set(v.Elem())
		detach(cp.Elem())
		return cp
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		return deepCopy(v.Elem())
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		cp := reflect.MakeSlice(t, v.Len(), v.Len())
		reflect.Copy(cp, v)
		if planOf(t.Elem()).refs {
			for i := range cp.Len() {
				detach(cp.Index(i))
			}
		}
		return cp
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		cp := reflect.MakeMapWithSize(t, v.Len())
		for it := v.MapRange(); it.Next(); {
			cp.SetMapIndex(deepCopy(it.Key()), deepCopy(it.Value()))
		}
		return cp
	case reflect.Struct, reflect.Array:
		if !planOf(t).refs {
			return v
		}
		cp := reflect.New(t).Elem()
		cp.Set(v)
		detach(cp)
		return cp
	default:
		return v
	}
}
