package xcall

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func newBenchUnixModelClient(b *testing.B) *http.Client {
	b.Helper()
	dir, err := os.MkdirTemp("/tmp", "vmcb-*")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "v.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		b.Fatal(err)
	}
	payload, err := json.Marshal(assistantwire.VoiceModels{
		Models: []assistantwire.ModelChoice{
			{ID: "voice-1", Name: "Voice 1"},
			{ID: "voice-2", Name: "Voice 2"},
			{ID: "voice-3", Name: "Voice 3"},
			{ID: "voice-4", Name: "Voice 4"},
			{ID: "voice-5", Name: "Voice 5"},
			{ID: "voice-6", Name: "Voice 6"},
		},
		Default: "voice-1",
	})
	if err != nil {
		b.Fatal(err)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(payload)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	b.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}
	return &http.Client{Transport: &http.Transport{DialContext: dial}, Timeout: 5 * time.Second}
}

func BenchmarkVoiceModels_Uncached(b *testing.B) {
	client := newBenchUnixModelClient(b)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		got, err := fetchPluginModels(ctx, client)
		if err != nil || got.Default != "voice-1" {
			b.Fatalf("fetchPluginModels = %+v %v", got, err)
		}
	}
}

func BenchmarkVoiceModels_CachedHit(b *testing.B) {
	client := newBenchUnixModelClient(b)
	ctx := context.Background()
	var cache PluginModelCache
	token := NewPluginRuntimeToken(new(int), 1)
	if _, err := cache.Get(ctx, "voice", token, client); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		got, err := cache.Get(ctx, "voice", token, client)
		if err != nil || got.Default != "voice-1" {
			b.Fatalf("cache.Get = %+v %v", got, err)
		}
	}
}

func BenchmarkVoiceModels_CachedParallel(b *testing.B) {
	client := newBenchUnixModelClient(b)
	ctx := context.Background()
	var cache PluginModelCache
	token := NewPluginRuntimeToken(new(int), 1)
	if _, err := cache.Get(ctx, "voice", token, client); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			got, err := cache.Get(ctx, "voice", token, client)
			if err != nil || got.Default != "voice-1" {
				b.Errorf("cache.Get = %+v %v", got, err)
				return
			}
		}
	})
}
