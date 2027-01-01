package proc

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// benchLookups runs f on registries of running proxies, a third of whose tools are actions, with the last tool's name.
func benchLookups(b *testing.B, f func(b *testing.B, reg *connector.Registry, last string)) {
	schema := json.RawMessage(`{"type":"object","properties":{"chat_id":{"type":"string"},"limit":{"type":"integer"}}}`)
	for _, size := range []struct{ conns, tools int }{{1, 3}, {4, 9}, {10, 15}} {
		b.Run(fmt.Sprintf("conns=%d/tools=%d", size.conns, size.conns*size.tools), func(b *testing.B) {
			reg := connector.NewRegistry(nil)
			var last string
			for i := range size.conns {
				id := "conn" + string(rune('a'+i))
				c := New(Config{ID: id, Name: id, Manifest: connector.Manifest{
					Capabilities: []connector.Capability{connector.CapStatus, connector.CapTools, connector.CapActions},
					AgentTools:   []string{id + "_read_1*"},
				}})
				c.status.State = connector.StateOK
				for j := range size.tools {
					tool := proto.Tool{Description: strings.Repeat("does a thing. ", 30), InputSchema: schema}
					if j%3 == 2 {
						tool.Name = fmt.Sprintf("%s_act_%d", id, j)
						c.actions = append(c.actions, tool)
					} else {
						tool.Name = fmt.Sprintf("%s_read_%d", id, j)
						c.tools = append(c.tools, tool)
					}
					last = tool.Name
				}
				if err := reg.Add(c); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			f(b, reg, last)
		})
	}
}

// BenchmarkToolLookupList lists every tool.
func BenchmarkToolLookupList(b *testing.B) {
	benchLookups(b, func(b *testing.B, reg *connector.Registry, _ string) {
		for b.Loop() {
			reg.Tools(b.Context())
		}
	})
}

// BenchmarkToolLookupDelegable asks of every listed tool what a delegated read depends on.
func BenchmarkToolLookupDelegable(b *testing.B) {
	benchLookups(b, func(b *testing.B, reg *connector.Registry, _ string) {
		for b.Loop() {
			for _, tool := range reg.Tools(b.Context()) {
				if c := reg.Owner(tool.Name); reg.ReadOnly(tool.Name) && connector.DelegableRead(c, tool.Name) {
					connector.ChatProvider(c)
				}
			}
		}
	})
}

// BenchmarkToolLookupOffers looks up the last action.
func BenchmarkToolLookupOffers(b *testing.B) {
	benchLookups(b, func(b *testing.B, reg *connector.Registry, last string) {
		for b.Loop() {
			reg.Offers(last)
		}
	})
}

// BenchmarkToolLookupOffersParallel has every goroutine take the registry's and the last connector's lock.
func BenchmarkToolLookupOffersParallel(b *testing.B) {
	benchLookups(b, func(b *testing.B, reg *connector.Registry, last string) {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				reg.Offers(last)
			}
		})
	})
}
