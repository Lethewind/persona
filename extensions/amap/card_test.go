package main

import (
	"context"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func checkValidView(t *testing.T, v *wire.View, compact bool) {
	t.Helper()
	if err := exttest.CheckView(mustJSON(t, v), compact); err != nil {
		t.Fatalf("invalid view (compact=%v): %v\n%s", compact, err, mustJSON(t, v))
	}
}

func TestOverviewCard(t *testing.T) {
	f := newFake(t)

	// Unconfigured key renders an empty state without touching AMap.
	unconf := newApp()
	unconf.probe = false
	v, err := unconf.renderCard(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatal(err)
	}
	checkValidView(t, v, true)
	if v.Sections[0].Items[0].Type != wire.ComponentEmpty {
		t.Fatalf("expected empty state, got %+v", v.Sections)
	}

	// Configured key shows monthly usage stats and zero network calls on render.
	a, _ := testApp(t, f)
	mustCall(t, a, "amap_search", `{"keywords":"北京南站"}`)
	before := f.count("")
	v, err = a.renderCard(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatal(err)
	}
	checkValidView(t, v, true)
	if f.count("") != before {
		t.Fatalf("overview card made network requests")
	}
	if len(v.Sections) != 1 || v.Sections[0].Items[0].Type != wire.ComponentStatGrid || v.Sections[0].Items[0].Stats[0].Value != "1 次" {
		t.Fatalf("unexpected card view: %+v", v.Sections)
	}

	// Paused quota group surfaces a warning row on the card.
	f.queue("/v5/place/text", refusal("10003", "DAILY_QUERY_OVER_LIMIT"))
	_, _ = call(t, a, "amap_search", `{"keywords":"火锅"}`)
	v, err = a.renderCard(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatal(err)
	}
	checkValidView(t, v, true)
	if len(v.Sections[0].Items) < 2 || v.Sections[0].Items[1].Badge.Tone != wire.ToneCaution {
		t.Fatalf("expected pause warning on card: %+v", v.Sections[0].Items)
	}
}
