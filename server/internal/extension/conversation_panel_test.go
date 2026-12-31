package extension

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func withConversationPanel(t *testing.T, item map[string]any, hub ...any) []byte {
	t.Helper()
	return with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{"ui": []any{item}}
		m["permissions"] = map[string]any{"hub": hub}
	})
}

// A side panel opened from a conversation: only a side panel may be one, it may have an icon, it is offered only for
// the kinds of conversation the extension may read, and being told which one is open is agreed to like a permission.
func TestConversationPanelDeclaration(t *testing.T) {
	panel := map[string]any{"id": "p", "title": "Notes", "placement": "side_panel", "icon": "doc", "conversation": true}
	told := mustParse(t)(withConversationPanel(t, panel, "assistant.read", "agents.read"))
	for name, c := range map[string]struct {
		granted []string
		want    []wire.UIConversationKind
	}{
		"both":      {[]string{"assistant.read", "agents.read"}, []wire.UIConversationKind{"assistant", "agent"}},
		"assistant": {[]string{"assistant.read"}, []wire.UIConversationKind{"assistant"}},
		"agents":    {[]string{"agents.read"}, []wire.UIConversationKind{"agent"}},
		"neither":   {[]string{"todos.read"}, nil},
	} {
		if got := told.UIs()[0].ConversationKinds(c.granted); !slices.Equal(got, c.want) {
			t.Errorf("%s: offered for %v, want %v", name, got, c.want)
		}
	}
	if _, err := Parse(withConversationPanel(t, map[string]any{"id": "p", "title": "Notes", "placement": "nav_page", "conversation": true}, "agents.read")); err == nil {
		t.Error("a nav_page opened from a conversation was accepted")
	}
	plain := mustParse(t)(withConversationPanel(t, map[string]any{"id": "p", "title": "Notes", "placement": "side_panel"}, "assistant.read", "agents.read"))
	if kinds := plain.UIs()[0].ConversationKinds([]string{"assistant.read", "agents.read"}); kinds != nil {
		t.Errorf("a panel that did not ask is offered for %v", kinds)
	}
	if Digest(plain) == Digest(told) {
		t.Error("being told which conversation is open is agreed to")
	}
	const line = "知道你正在看哪个会话"
	if got := fmt.Sprint(Explain(told)); !strings.Contains(got, line) {
		t.Errorf("explained: %s", got)
	}
	if got := fmt.Sprint(Added(plain, told)); !strings.Contains(got, line) {
		t.Errorf("an upgrade that starts asking says so: %s", got)
	}
	if got := fmt.Sprint(Added(told, told)); strings.Contains(got, line) {
		t.Errorf("asked again: %s", got)
	}
}

// The panel is told of a conversation only when its manifest asked, the grant reads that kind, and the app named it whole.
func TestConversationPanelIsToldOnlyWhatItMayRead(t *testing.T) {
	asked, plain := UIItem{Placement: "side_panel", Conversation: true}, UIItem{Placement: "side_panel"}
	agent := &wire.UIConversation{Kind: "agent", ID: "s1", MachineID: "m1"}
	both := []string{ScopeAssistantRead, ScopeAgentsRead}
	for name, c := range map[string]struct {
		panel   UIItem
		beside  *wire.UIConversation
		granted []string
		told    bool
	}{
		"an Agent session":            {asked, agent, both, true},
		"a Persona conversation":      {asked, &wire.UIConversation{Kind: "assistant", ID: "c1"}, both, true},
		"an Agent, not granted":       {asked, agent, []string{ScopeAssistantRead}, false},
		"a Persona chat, not granted": {asked, &wire.UIConversation{Kind: "assistant", ID: "c1"}, []string{ScopeAgentsRead}, false},
		"no computer":                 {asked, &wire.UIConversation{Kind: "agent", ID: "s1"}, both, false},
		"an unknown kind":             {asked, &wire.UIConversation{Kind: "other", ID: "s1"}, both, false},
		"no conversation":             {asked, nil, both, false},
		"a panel that did not ask":    {plain, agent, both, false},
		"a page that is not a panel":  {UIItem{Placement: "nav_page", Conversation: true}, agent, both, false},
	} {
		if got := c.panel.Beside(c.beside, c.granted); (got != nil) != c.told || c.told && got != c.beside {
			t.Errorf("%s: told %v", name, got)
		}
	}
}

// Beside a conversation a panel's row may open a file in the app's own viewer. Nowhere else, and nothing more with it.
func TestConversationPanelOpensFiles(t *testing.T) {
	const file = "persona://file/m1/%2Fwork%2Ftrip%2Froute.html"
	panel, _ := Slot("side_panel")
	beside, page := panel, UISlot{Name: "nav_page", Size: SizeFull}
	beside.Beside = true
	for _, c := range []struct {
		name string
		slot UISlot
		open string
		kept bool
	}{
		{"beside a conversation", beside, file, true},
		{"a panel without one", panel, file, false},
		{"a page", page, file, false},
		{"a session, as before", beside, "persona://session/m1/s1", true},
		{"a website", beside, "https://example.com/route.html", false},
		{"a relative path", beside, "persona://file/m1/route.html", false},
		{"a path that climbs", beside, "persona://file/m1/%2Fwork%2F..%2Froute.html", false},
		{"another extension's terminal", beside, "persona://ext-terminal/other/t1", false},
	} {
		v := &View{Sections: []Section{{Items: []UIElem{{Type: "row", Title: "route.html", Action: &UIAction{ID: "open", Open: c.open}}}}}}
		_, err := FitForExtension(v, c.slot, UIVersion, "example-files", nil)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if kept := len(Actions(v)) == 1; kept != c.kept {
			t.Errorf("%s: kept=%v, want %v", c.name, kept, c.kept)
		}
	}
}
