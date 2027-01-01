package connector

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// listFake hands out its own lists, which may have room after their end, as a decoded list does.
type listFake struct {
	*fake
	man            Manifest
	tools, actions []proto.Tool
}

func (f *listFake) Manifest() Manifest    { return f.man }
func (f *listFake) Tools() []proto.Tool   { return f.tools }
func (f *listFake) Actions() []proto.Tool { return f.actions }

// declared are the tools f offers by its manifest: read tools, then actions.
func (f *listFake) declared() (out []proto.Tool) {
	if f.man.Has(CapTools) {
		out = append(out, f.tools...)
	}
	if f.man.Has(CapActions) {
		out = append(out, f.actions...)
	}
	return out
}

func randomListFake(rnd *rand.Rand, id string) *listFake {
	list := func() []proto.Tool {
		if rnd.IntN(4) == 0 {
			return nil
		}
		out := make([]proto.Tool, 0, 8)
		for range rnd.IntN(5) {
			prefix := []string{id, id, id, id + "x", "aa"}[rnd.IntN(5)]
			verb := []string{"read", "send", "hidden", "agent", "messages", "my_chats", "workspace_read", "allmessages", "allchats", "chats_old"}[rnd.IntN(10)]
			out = append(out, proto.Tool{Name: prefix + "_" + verb, Description: []string{"one", "two"}[rnd.IntN(2)]})
		}
		return out
	}
	f := &listFake{fake: &fake{id: id, status: Status{State: StateOK}}, tools: list(), actions: list(),
		man: Manifest{Proxy: true, AgentTools: []string{"*_agent"}, Unlisted: []string{"*_hidden"}}}
	for _, c := range []Capability{CapTools, CapActions} {
		if rnd.IntN(4) > 0 {
			f.man.Capabilities = append(f.man.Capabilities, c)
		}
	}
	if rnd.IntN(4) == 0 {
		f.man.Capabilities = append(f.man.Capabilities, CapStatus)
		f.status.State = StateError
	}
	return f
}

// Every answer about a tool follows from the lists the connectors declare, and leaves those lists alone.
func TestToolLookupsFollowDeclaredLists(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 500 {
		r := NewRegistry(nil)
		fakes := map[string]*listFake{}
		var own, before [][]proto.Tool // each fake's arrays to their full capacity
		var agents, assistant []proto.Tool
		names := []string{"", "_", "aa", "aa_", "zz_read"}
		for _, id := range []string{"bb", "aa", "cc"}[:rnd.IntN(4)] {
			f := randomListFake(rnd, id)
			if err := r.Add(f); err != nil {
				t.Fatal(err)
			}
			fakes[id] = f
			for _, list := range [][]proto.Tool{f.tools[:cap(f.tools)], f.actions[:cap(f.actions)]} {
				own, before = append(own, list), append(before, slices.Clone(list))
			}
			for _, tl := range slices.Concat(f.tools, f.actions) {
				names = append(names, tl.Name, tl.Name+"x")
			}
			var toolNames []string
			for _, tl := range f.declared() {
				toolNames = append(toolNames, tl.Name)
				switch {
				case f.status.State != StateOK, !strings.HasPrefix(tl.Name, id+"_"),
					strings.HasSuffix(tl.Name, "_hidden"), strings.HasSuffix(tl.Name, "_workspace_read"):
				case strings.HasSuffix(tl.Name, "_agent"):
					agents = append(agents, tl)
				default:
					assistant = append(assistant, tl)
				}
			}
			if got := ToolNames(f); !reflect.DeepEqual(got, toolNames) {
				t.Fatalf("ToolNames = %#v, want %#v", got, toolNames)
			}
			chat := slices.ContainsFunc(toolNames, func(n string) bool {
				return strings.HasSuffix(n, "_messages") || strings.HasSuffix(n, "_chats")
			})
			if got := ChatProvider(f); got != chat {
				t.Fatalf("ChatProvider = %v with %v", got, toolNames)
			}
		}
		for _, name := range names {
			id, _, _ := strings.Cut(name, "_")
			f := fakes[id]
			if got := r.Get(id); f == nil && got != nil || f != nil && got != Connector(f) {
				t.Fatalf("Get(%q) = %v", id, got)
			}
			offered := f != nil && slices.ContainsFunc(f.declared(), func(tl proto.Tool) bool { return tl.Name == name })
			if got := r.Offers(name); got != offered {
				t.Fatalf("Offers(%q) = %v", name, got)
			}
		}
		for _, side := range []struct {
			agents bool
			want   []proto.Tool
		}{{true, agents}, {false, assistant}} {
			got := r.ToolsFor(t.Context(), side.agents)
			if !reflect.DeepEqual(got, side.want) {
				t.Fatalf("ToolsFor(%v) = %#v, want %#v", side.agents, got, side.want)
			}
			for i := range got {
				got[i].Name = "changed by the caller"
			}
		}
		if !reflect.DeepEqual(own, before) {
			t.Fatal("a lookup or its caller changed a connector's own list")
		}
	}
}

// A built-in definition is localized in the answer, not in the connector's own list.
func TestToolLookupLocalizesACopy(t *testing.T) {
	def := prompts.Tool("mail_read")
	f := &listFake{fake: &fake{id: "mail", status: Status{State: StateOK}}, man: Manifest{Proxy: true, Capabilities: []Capability{CapTools}},
		tools: []proto.Tool{{Name: def.Name, Description: def.Description, InputSchema: def.InputSchema}}}
	r := NewRegistry(nil)
	if err := r.Add(f); err != nil {
		t.Fatal(err)
	}
	got := r.ToolsFor(i18n.With(t.Context(), i18n.En), false)
	if len(got) != 1 || got[0].Description == def.Description || f.tools[0].Description != def.Description {
		t.Fatalf("localized %v, the connector's own list %v", got, f.tools)
	}
}
