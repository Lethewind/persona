package traytell

import (
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
)

type countedRows struct {
	calls *atomic.Int64
	Value string
}

func (r *countedRows) MarshalJSON() ([]byte, error) {
	r.calls.Add(1)
	return json.Marshal(r.Value)
}

func TestCachedRowsUsesGenerationAsInvalidation(t *testing.T) {
	owner, calls := &struct{}{}, &atomic.Int64{}
	value := &countedRows{calls: calls, Value: "first"}
	first := CachedRows(owner, 1, value)
	second := CachedRows(owner, 2, value)
	if string(first()) != `"first"` || string(first()) != `"first"` || calls.Load() != 1 {
		t.Fatalf("same generation marshals = %d", calls.Load())
	}
	value.Value = "second"
	if string(first()) != `"first"` {
		t.Fatal("same-generation read did not retain its snapshot")
	}
	if string(second()) != `"second"` || calls.Load() != 2 {
		t.Fatalf("new generation = %s, marshals %d", second(), calls.Load())
	}
}

func benchmarkTrayRows(n int) []map[string]any {
	rows := make([]map[string]any, n)
	for i := range rows {
		rows[i] = map[string]any{"id": fmt.Sprintf("todo-%04d", i), "title": "historical work", "agents": []any{}}
	}
	return rows
}

func BenchmarkRows5000Cached(b *testing.B) {
	owner, rows := &struct{}{}, benchmarkTrayRows(5000)
	read := CachedRows(owner, 1, rows)
	read()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if len(read()) == 0 {
			b.Fatal("empty rows")
		}
	}
}

func BenchmarkRows5000Direct(b *testing.B) {
	rows := benchmarkTrayRows(5000)
	b.ReportAllocs()
	for b.Loop() {
		raw, err := json.Marshal(rows)
		if err != nil || len(raw) == 0 {
			b.Fatal(err)
		}
	}
}
