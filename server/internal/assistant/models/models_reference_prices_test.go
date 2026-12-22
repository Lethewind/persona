package models

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

type priceTestHostStub struct{ Host }

// PhysicalDeviceLayer is absent from this lightweight test host.
func (priceTestHostStub) PhysicalDeviceLayer() DeviceLayer { return nil }

type priceTestHost struct {
	priceTestHostStub
	*platformtest.FakeBase
}

func newPriceTestComponent(t *testing.T) (*Component, *priceTestHost) {
	t.Helper()
	h := &priceTestHost{FakeBase: platformtest.NewBase(t)}
	return New(h), h
}

func openRouterFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/openrouter_models.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// withFixtureBook gives c the fixture's list, as a read would.
func withFixtureBook(t *testing.T, c *Component) {
	t.Helper()
	list, err := parseReferencePrices(openRouterFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	c.refPrices.book.Store(newReferenceBook(time.Unix(0, 0), list))
}

func refPrice(in, out float64, cache ...float64) proto.ModelPrice {
	p := proto.ModelPrice{Input: in, Output: out}
	slots := []**float64{&p.CacheRead, &p.CacheWrite, &p.CacheWrite1h}
	for i, v := range cache {
		if v > 0 {
			*slots[i] = ptr(v)
		}
	}
	return p
}

// The list keeps the closed-weight models priced in input and output, per million tokens, at their default tier; a
// Google model's cache write is its input price, not the list's five minutes of storage.
func TestParseReferencePrices(t *testing.T) {
	list, err := parseReferencePrices(openRouterFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]proto.ModelPrice{}
	for _, e := range list {
		got[e.ID] = e.Price
	}
	want := map[string]proto.ModelPrice{
		"anthropic/claude-opus-5.5":  refPrice(4, 20, 0.2, 5, 8),
		"anthropic/claude-haiku-5.5": refPrice(0.1, 0.5, 0.01, 0.125, 0.2),
		"google/gemini-4-neon":       refPrice(3, 15, 0.15, 3),
		"openai/gpt-5.5":             refPrice(5, 30, 0.5),
		"openai/gpt-6.2-sol":         refPrice(2, 10, 0.1, 2.5),
		"openai/gpt-5.3-codex":       refPrice(1.75, 14, 0.175),
		"acme/twin-1.2":              refPrice(1, 2),
		"acme-labs/twin-1-2":         refPrice(3, 4),
		"acme/same-2.0":              refPrice(1, 2),
		"acme-labs/same-2-0":         refPrice(1, 2),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parsed\n%v\nwant\n%v", got, want)
	}
}

func TestParseReferencePricesRefusesUselessLists(t *testing.T) {
	for _, body := range []string{``, `<html>`, `{"data":[]}`, `{"data":[{"id":"z/open","is_open_weight":true,"pricing":{"prompt":"1","completion":"1"}}]}`} {
		if _, err := parseReferencePrices([]byte(body)); err == nil {
			t.Errorf("%q: no error", body)
		}
	}
}

func TestReferencePriceKey(t *testing.T) {
	for id, want := range map[string]string{
		"anthropic/claude-opus-5.5":      "claude-opus-5-5",
		"claude-opus-5-5":                "claude-opus-5-5",
		"Claude-Opus-5-5[1m]":            "claude-opus-5-5",
		"claude-sonnet-4-5-20250929":     "claude-sonnet-4-5",
		"qwen/qwen3.8-27b":               "qwen3-8-27b",
		"openai/gpt-5.1-codex-max":       "gpt-5-1-codex-max",
		"deepseek/deepseek-v4.1-flash":   "deepseek-v4-1-flash",
		"google/gemini-4-neon":           "gemini-4-neon",
		"x/a.b":                          "a.b",
		"google/gemini-4-neon-high[1m]":  "gemini-4-neon-high",
		"MiniMax-M2.7":                   "minimax-m2-7",
		"qwen/qwen3.5-plus-20260420":     "qwen3-5-plus",
		"openai/gpt-4o-2024-11-20":       "gpt-4o-2024-11-20",
		"anthropic/claude-opus-5.5:fast": "claude-opus-5-5:fast",
	} {
		if got := referencePriceKey(id); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
}

// The catalog's own price wins; the list fills only models the catalog has no price for; an id with a thinking level
// is priced as its base only when the full id is unknown; nothing is guessed.
func TestModelPrice(t *testing.T) {
	c, _ := newPriceTestComponent(t)
	if p := c.modelPrice("gemini-4-neon-high"); p != nil {
		t.Fatalf("no list read yet, but gemini-4-neon-high has %+v", *p)
	}
	if p := c.modelPrice("claude-opus-5-5-high"); p == nil || p.Input != 4 {
		t.Fatalf("claude-opus-5-5-high without a list: %+v, want the catalog's Opus 5.5", p)
	}
	withFixtureBook(t, c)
	catalogGLM := *mustCatalog(t, "glm-5.3").Price
	for id, want := range map[string]*proto.ModelPrice{
		"claude-opus-5-5":                  ptr(refPrice(4, 20, 0.2, 5, 8)),
		"claude-opus-5-5-high":             ptr(refPrice(4, 20, 0.2, 5, 8)),
		"Antigravity/Claude-Opus-5-5-HIGH": ptr(refPrice(4, 20, 0.2, 5, 8)),
		"claude-haiku-5-5":                 ptr(refPrice(0.1, 0.5, 0.01, 0.125, 0.2)), // the catalog lists it without a price
		"glm-5.3":                          &catalogGLM,                               // the catalog's, not the host's
		"glm-5.4":                          nil,                                       // open weight: not from the list
		"gemini-4-neon":                    ptr(refPrice(3, 15, 0.15, 3)),
		"gemini-4-neon-high":               ptr(refPrice(3, 15, 0.15, 3)),
		"gemini-4-neon-xhigh[1m]":          ptr(refPrice(3, 15, 0.15, 3)),
		"google/gemini-4-neon-low":         ptr(refPrice(3, 15, 0.15, 3)),
		"gemini-4-neon-max":                nil, // max is part of model names, never stripped
		"gemini-4-neon:batch":              nil,
		"gpt-5.5":                          ptr(refPrice(5, 30, 0.5)),
		"gpt-5-5":                          ptr(refPrice(5, 30, 0.5)),
		"openai/gpt-6.2-sol":               ptr(refPrice(2, 10, 0.1, 2.5)),
		"gpt-5.3-codex":                    ptr(refPrice(1.75, 14, 0.175)),
		"gpt-5.5-mini":                     nil,
		"twin-1.2":                         nil, // two entries price it differently
		"same-2.0":                         ptr(refPrice(1, 2)),
		"no-weight-field":                  nil,
		"free-model":                       nil,
		"half-priced":                      nil,
		"auto":                             nil,
		"claude-opus-latest":               nil,
		"unknown-model-high":               nil,
	} {
		got := c.modelPrice(id)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %s, want %s", id, describePrice(got), describePrice(want))
		}
	}
}

func mustCatalog(t *testing.T, id string) proto.ProviderModel {
	t.Helper()
	m, ok := CatalogModel(id)
	if !ok || m.Price == nil {
		t.Fatalf("catalog has no priced %s", id)
	}
	return m
}

func describePrice(p *proto.ModelPrice) string {
	if p == nil {
		return "none"
	}
	opt := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprintf("%g", *v)
	}
	return fmt.Sprintf("%g/%g %s %s %s", p.Input, p.Output, opt(p.CacheRead), opt(p.CacheWrite), opt(p.CacheWrite1h))
}

// The catalog route answers a model only the list prices, with its price, and leaves out what nobody knows.
func TestCatalogLookupReferencePrices(t *testing.T) {
	c, _ := newPriceTestComponent(t)
	withFixtureBook(t, c)
	got, err := catalogLookup([]string{"gemini-4-neon-high", "nothing-anyone-knows", "claude-opus-5-5-high"}, c.modelPrice)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "gemini-4-neon-high" || got[1].ID != "claude-opus-5-5-high" {
		t.Fatalf("answered %+v", got)
	}
	if !reflect.DeepEqual(got[0], proto.ProviderModel{ID: "gemini-4-neon-high", Price: ptr(refPrice(3, 15, 0.15, 3))}) {
		t.Fatalf("gemini-4-neon-high: %+v", got[0])
	}
	if got[1].Price == nil || got[1].Price.Input != 4 {
		t.Fatalf("claude-opus-5-5-high: %+v", got[1])
	}
}

func fixtureServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *http.Client) {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	cl := srv.Client()
	cl.CheckRedirect = referencePricesClient().CheckRedirect
	return srv, cl
}

// A read is a plain GET: no credentials, no redirect followed, at most 8 MiB, https only.
func TestReadReferencePrices(t *testing.T) {
	body := openRouterFixture(t)
	var seen http.Header
	srv, cl := fixtureServer(t, func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		switch r.URL.Path {
		case "/api/v1/models":
			_, _ = w.Write(body)
		case "/moved":
			http.Redirect(w, r, "/api/v1/models", http.StatusFound)
		case "/big":
			_, _ = w.Write([]byte(`{"data":[`))
			_, _ = w.Write([]byte(strings.Repeat(" ", referencePricesMaxBytes)))
		default:
			http.Error(w, "no", http.StatusInternalServerError)
		}
	})
	ctx := context.Background()
	list, err := readReferencePrices(ctx, cl, srv.URL+"/api/v1/models")
	if err != nil || len(list) != 10 {
		t.Fatalf("read %d entries, %v", len(list), err)
	}
	for _, h := range []string{"Authorization", "Cookie", "X-Api-Key"} {
		if seen.Get(h) != "" {
			t.Errorf("the read sent %s", h)
		}
	}
	for path, want := range map[string]string{"/moved": "HTTP 302", "/big": "over 8 MiB", "/fails": "HTTP 500"} {
		if _, err := readReferencePrices(ctx, cl, srv.URL+path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
	}
	if _, err := readReferencePrices(ctx, cl, strings.Replace(srv.URL, "https://", "http://", 1)+"/api/v1/models"); err == nil {
		t.Error("an http address was read")
	}
}

// A good read is put in place and in the database; a restart takes the stored list; a failed read keeps what was there.
func TestReferencePricesStoredAndKept(t *testing.T) {
	ok := true
	srv, cl := fixtureServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !ok {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		_, _ = w.Write(openRouterFixture(t))
	})
	c, h := newPriceTestComponent(t)
	now := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	if n, err := c.refreshReferencePrices(context.Background(), cl, srv.URL, now); err != nil || n != 10 {
		t.Fatalf("refresh: %d, %v", n, err)
	}
	var stored storedReferencePrices
	if found, err := h.Store().Setting(context.Background(), referencePricesKey, &stored); err != nil || !found {
		t.Fatalf("not stored: %v", err)
	}
	if stored.Source != "openrouter" || !stored.ReadAt.Equal(now) || len(stored.Models) != 10 {
		t.Fatalf("stored %+v", stored)
	}

	ok = false
	if _, err := c.refreshReferencePrices(context.Background(), cl, srv.URL, now.Add(time.Hour)); err == nil {
		t.Fatal("a failed read reported no error")
	}
	if p := c.modelPrice("gemini-4-neon"); p == nil || p.Input != 3 {
		t.Fatalf("a failed read dropped the prices: %+v", p)
	}

	restarted := New(&priceTestHost{FakeBase: h.FakeBase})
	if p := restarted.modelPrice("gemini-4-neon"); p != nil {
		t.Fatal("priced before loading")
	}
	restarted.loadReferencePrices(context.Background())
	if p := restarted.modelPrice("gemini-4-neon-high"); p == nil || p.Input != 3 || p.CacheWrite == nil || *p.CacheWrite != 3 {
		t.Fatalf("after a restart: %+v", p)
	}
}

// One line per good read; for failures, one line at the first and one at the recovery, retried sooner, doubling.
func TestReferenceReads(t *testing.T) {
	var r referenceReads
	boom := errors.New("dial tcp: no route to host")
	wait, line := r.after(0, boom)
	if wait != 5*time.Minute || !strings.Contains(line, "not read (dial tcp: no route to host)") {
		t.Fatalf("first failure: %s %q", wait, line)
	}
	var waits []time.Duration
	for range 10 {
		wait, line = r.after(0, boom)
		if line != "" {
			t.Fatalf("a repeated failure logged %q", line)
		}
		waits = append(waits, wait)
	}
	if waits[0] != 10*time.Minute || waits[1] != 20*time.Minute || waits[len(waits)-1] != 24*time.Hour {
		t.Fatalf("retries %v", waits)
	}
	wait, line = r.after(42, nil)
	if wait != 24*time.Hour || line != "model prices: read 42 priced models from openrouter.ai after 11 failed reads" {
		t.Fatalf("recovery: %s %q", wait, line)
	}
	if _, line = r.after(42, nil); line != "model prices: read 42 priced models from openrouter.ai" {
		t.Fatalf("next read: %q", line)
	}
}
