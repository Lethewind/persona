package infotag

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestExitTagAndKBWriteTagCLISkipVsRealTimeout(t *testing.T) {
	ctx := context.Background()

	// 1. Main space + CLI launcher skips synchronous tagging (ExitCLISkipped) and KBWriteTag falls back
	// to the conversation's CategoryState: ordinary conversation succeeds (known=true, cats=nil),
	// finance-tagged conversation preserves ["finance"], and store read error fails closed (known=false).
	c, h := newFake(t)
	h.floors = map[string][]string{"": nil, "qa-plain": nil}
	h.spaces = map[string]string{"s-general": "", "s-finance": "", "s-plain": "qa-plain"}
	h.store.rows["s-finance"] = []db.InfoCategory{{Category: "finance", By: ByModel}}
	var hello1 assistantwire.Hello
	hello1.Models.TriageAI = &ai.Config{BaseURL: "http://unused.invalid", ViaMachine: "server", RunLauncher: "claude", Model: "m-cli"}
	h.FakeBase.SetHello(hello1)
	h.mc = models.New(&infoCoolModelsHost{base: h.FakeBase})

	cats, known, cliSkipped, tagErr := c.ExitTag(ctx, "Regular deployment status note", "s-general", "", time.Second, true)
	if tagErr != nil || !cliSkipped || !known || len(cats) != 0 {
		t.Fatalf("main-space CLI ExitTag = (cats=%v, known=%v, tagErr=%v, cliSkipped=%v), want ([], true, nil, true)", cats, known, tagErr, cliSkipped)
	}
	wbCats, wbKnown, tagErr := c.KBWriteTag(ctx, "Regular deployment status note", "s-general", "", time.Second, true)
	if tagErr != nil || !wbKnown || len(wbCats) != 0 {
		t.Fatalf("main-space CLI general KBWriteTag = (cats=%v, known=%v), want ([], true)", wbCats, wbKnown)
	}
	wbCats, wbKnown, tagErr = c.KBWriteTag(ctx, "Budget follow-up note", "s-finance", "", time.Second, true)
	if tagErr != nil || !wbKnown || !slices.Equal(wbCats, []string{"finance"}) {
		t.Fatalf("main-space CLI finance conversation KBWriteTag = (cats=%v, known=%v), want ([finance], true)", wbCats, wbKnown)
	}
	h.store.fail = errors.New("store read failure")
	_, wbKnown, tagErr = c.KBWriteTag(ctx, "Note while store down", "s-general", "", time.Second, true)
	if wbKnown || tagErr != nil {
		t.Fatal("main-space CLI KBWriteTag with CategoryState read failure must fail closed (known=false)")
	}
	h.store.fail = nil

	// 2. Direct HTTP model failure/timeout returns ExitTimedOut and KBWriteTag fails closed (known=false).
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "upstream timeout", http.StatusGatewayTimeout)
	}))
	defer srv.Close()

	c2, h2 := newFake(t)
	h2.floors = map[string][]string{"": nil}
	var hello2 assistantwire.Hello
	hello2.Models.TriageAI = &ai.Config{BaseURL: srv.URL, APIKey: "k", Model: "m-direct"}
	h2.FakeBase.SetHello(hello2)
	h2.mc = models.New(&infoCoolModelsHost{base: h2.FakeBase})

	_, known2, cliSkipped2, tagErr := c2.ExitTag(ctx, "Direct API failing text", "s-general", "", time.Second, true)
	if tagErr == nil || cliSkipped2 || !known2 || calls.Load() == 0 {
		t.Fatalf("direct API failing ExitTag = (known=%v, tagErr=%v, cliSkipped=%v, calls=%d), want (true, error, false, >0)", known2, tagErr, cliSkipped2, calls.Load())
	}
	_, wbKnown2, tagErr := c2.KBWriteTag(ctx, "Direct API failing text", "s-general", "", time.Second, true)
	if wbKnown2 || tagErr == nil {
		t.Fatal("real tagging failure must fail closed in KBWriteTag (known=false)")
	}
}
