package models

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/netproxy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/spendcap"
)

// Reference prices from OpenRouter's public model list (#25200, docs/integrations/launchers.md "Reference prices"). The
// built-in catalog prices only the models it lists, so a reply on Gemini or GPT had no cost estimate. The manager reads
// GET https://openrouter.ai/api/v1/models a minute after it starts and then once a day: no key, no cookie, nothing of
// the user's, through the process's proxy environment. The last good list is kept in the settings table, so a restart
// prices models before the next read, and a read that fails keeps it. With nothing ever read, the catalog alone prices.
//
// A price from the list fills only a gap: the catalog's own price always wins (modelPrice). Entries the list prices
// differently from the model's maker are left out (referenceEntry): an open-weight model's top-level price is the
// cheapest third-party host's, often a quantized one, not the maker's. The figures are estimates, never a bill.

const (
	referencePricesURL = "https://openrouter.ai/api/v1/models"
	// referencePricesKey is the settings key of the last good list (storedReferencePrices).
	referencePricesKey = "models.reference_prices"
	// referencePricesSource names the list in the stored value.
	referencePricesSource = "openrouter"
	// The first read waits this long after start, so it never competes with the manager's own start.
	referencePricesFirst = time.Minute
	referencePricesEvery = 24 * time.Hour
	// A failed read is tried again after referencePricesRetry, doubling, at most referencePricesEvery.
	referencePricesRetry    = 5 * time.Minute
	referencePricesTimeout  = 30 * time.Second
	referencePricesMaxBytes = 8 << 20 // the list was 0.9 MB on 2026-12-07
)

// referenceEffortSuffixes are the thinking levels an agent appends to a model id (Antigravity's gemini-4-neon-high,
// claude-opus-5-5-high). "max" is left out: it is also part of model names (qwen3.8-max, gpt-5.1-codex-max), so
// stripping it could price a model as a cheaper one.
var referenceEffortSuffixes = []string{"low", "medium", "high", "xhigh"}

// referencePrice is one usable entry of the list, its price in USD per million tokens.
type referencePrice struct {
	ID    string           `json:"id"`
	Price proto.ModelPrice `json:"price"`
}

// storedReferencePrices is the settings value: the last list read, the usable entries only.
type storedReferencePrices struct {
	Source string           `json:"source"`
	ReadAt time.Time        `json:"read_at"`
	Models []referencePrice `json:"models"`
}

// referenceBook is the list by price key (referencePriceKey). Keys two entries price differently are left out.
type referenceBook struct {
	readAt time.Time
	byKey  map[string]proto.ModelPrice
}

// referencePrices is the component's current book; nil until the database or a read gave one.
type referencePrices struct {
	book atomic.Pointer[referenceBook]
}

func newReferenceBook(readAt time.Time, list []referencePrice) *referenceBook {
	b := &referenceBook{readAt: readAt, byKey: make(map[string]proto.ModelPrice, len(list))}
	ambiguous := map[string]bool{}
	for _, e := range list {
		if !usablePrice(e.Price) {
			continue
		}
		key := referencePriceKey(e.ID)
		if key == "" || ambiguous[key] {
			continue
		}
		if have, ok := b.byKey[key]; ok && !samePrice(have, e.Price) {
			delete(b.byKey, key)
			ambiguous[key] = true
			continue
		}
		b.byKey[key] = e.Price
	}
	return b
}

// referencePriceKey is the catalog's key (vendor path, case, [1m] and a trailing date dropped) with a dot between two
// digits written as a dash, so claude-opus-5-5 and anthropic/claude-opus-5.5 meet, as the catalog's own rows do.
func referencePriceKey(id string) string {
	key := []byte(catalogGenerationKey(id))
	for i := 1; i+1 < len(key); i++ {
		if key[i] == '.' && isDigit(key[i-1]) && isDigit(key[i+1]) {
			key[i] = '-'
		}
	}
	return string(key)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// modelPrice is the reference price of a model id: the catalog's exact entry's, else the list's, else, for an id
// ending in a thinking level, the same for the id without it. Nil when none knows the model; never inherited from an
// earlier generation.
// ModelPrice returns the reference price of a model id from the catalog or fetched price list.
func (c *Component) ModelPrice(id string) *proto.ModelPrice {
	if c == nil {
		return nil
	}
	return c.modelPrice(id)
}

func (c *Component) modelPrice(id string) *proto.ModelPrice {
	if p := c.priceOf(id); p != nil {
		return p
	}
	key := normalizeCatalogID(id)
	for _, level := range referenceEffortSuffixes {
		if base, ok := strings.CutSuffix(key, "-"+level); ok && base != "" {
			return c.priceOf(base)
		}
	}
	return nil
}

func (c *Component) priceOf(id string) *proto.ModelPrice {
	if m, ok := CatalogModel(id); ok && m.InheritedFrom == "" && m.Price != nil {
		p := *m.Price
		return &p
	}
	if b := c.refPrices.book.Load(); b != nil {
		if p, ok := b.byKey[referencePriceKey(id)]; ok {
			return &p
		}
	}
	return nil
}

// UpkeepLoop runs the component's own loops until ctx ends: each machine's launchers' health (HealthLoop, in this
// goroutine) alongside reference prices and opt-in channel model discovery.
func (c *Component) UpkeepLoop(ctx context.Context) {
	c.loadSpendingCapPolicy(ctx, spendcap.Default())
	if ctrl, _ := c.workflowBudgetWiring(); ctrl != nil {
		c.loadWorkflowBudgetPolicy(ctx, ctrl)
	}
	go c.ReferencePricesLoop(ctx)
	go c.channelDiscoveryLoop(ctx)
	go c.ModelCanaryLoop(ctx)
	c.HealthLoop(ctx)
}

// ReferencePricesLoop keeps the reference prices until ctx ends: the stored list at once, then a read a minute after
// start and once a day, a failed one tried again sooner (referenceReads).
func (c *Component) ReferencePricesLoop(ctx context.Context) {
	c.loadReferencePrices(ctx)
	client := referencePricesClient()
	var reads referenceReads
	wait := referencePricesFirst
	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		n, err := c.refreshReferencePrices(ctx, client, referencePricesURL, time.Now())
		if ctx.Err() != nil {
			return
		}
		var line string
		wait, line = reads.after(n, err)
		if line != "" {
			c.host.Logf("%s", line)
		}
	}
}

// referenceReads is how the reads went lately, for the next wait and a quiet log: a line for each good read, for the
// first failure of a run and for the recovery after it, none for the failures between.
type referenceReads struct {
	failures int
}

func (r *referenceReads) after(n int, err error) (time.Duration, string) {
	if err == nil {
		line := fmt.Sprintf("model prices: read %d priced models from openrouter.ai", n)
		if r.failures > 0 {
			line += fmt.Sprintf(" after %d failed reads", r.failures)
		}
		r.failures = 0
		return referencePricesEvery, line
	}
	r.failures++
	wait := referencePricesRetry
	for i := 1; i < r.failures && wait < referencePricesEvery; i++ {
		wait *= 2
	}
	wait = min(wait, referencePricesEvery)
	if r.failures > 1 {
		return wait, ""
	}
	return wait, fmt.Sprintf("model prices: openrouter.ai not read (%v); keeping the last prices, trying again in %s", err, wait)
}

// loadReferencePrices takes the list the database kept, if any.
func (c *Component) loadReferencePrices(ctx context.Context) {
	st := c.host.Store()
	if st == nil {
		return
	}
	var stored storedReferencePrices
	ok, err := st.Setting(ctx, referencePricesKey, &stored)
	if err != nil {
		c.host.Logf("model prices: stored list not read: %v", err)
		return
	}
	if ok && stored.Source == referencePricesSource {
		c.refPrices.book.Store(newReferenceBook(stored.ReadAt, stored.Models))
	}
}

// refreshReferencePrices reads the list at url and, when it has usable prices, puts them in place and in the database.
// It answers how many entries were usable; a failure changes nothing.
func (c *Component) refreshReferencePrices(ctx context.Context, client *http.Client, url string, now time.Time) (int, error) {
	list, err := readReferencePrices(ctx, client, url)
	if err != nil {
		return 0, err
	}
	c.refPrices.book.Store(newReferenceBook(now, list))
	if st := c.host.Store(); st != nil {
		v := storedReferencePrices{Source: referencePricesSource, ReadAt: now.UTC(), Models: list}
		if err := st.PutSetting(ctx, referencePricesKey, v); err != nil {
			c.host.Logf("model prices: list not stored: %v", err)
		}
	}
	return len(list), nil
}

// referencePricesClient goes through the proxy the environment names (HTTPS_PROXY, NO_PROXY) and follows no
// redirect, so the request never goes anywhere but the list's address.
func referencePricesClient() *http.Client {
	cl := netproxy.EnvHTTPClient(referencePricesTimeout)
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return cl
}

// readReferencePrices reads the list: a plain GET with no credentials, at most referencePricesMaxBytes.
func readReferencePrices(ctx context.Context, client *http.Client, url string) ([]referencePrice, error) {
	if !strings.HasPrefix(url, "https://") {
		return nil, errors.New("not an https address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Persona")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, referencePricesMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > referencePricesMaxBytes {
		return nil, fmt.Errorf("the list is over %d MiB", referencePricesMaxBytes>>20)
	}
	return parseReferencePrices(body)
}

// parseReferencePrices reads OpenRouter's list (data[].id, is_open_weight, pricing: USD per token, as strings) into
// the entries a price can be taken from (referenceEntry). A list with none is a failure, so a broken answer never
// replaces a good one.
func parseReferencePrices(body []byte) ([]referencePrice, error) {
	var doc struct {
		Data []struct {
			ID           string                     `json:"id"`
			IsOpenWeight *bool                      `json:"is_open_weight"`
			Pricing      map[string]json.RawMessage `json:"pricing"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("not a model list: %w", err)
	}
	var out []referencePrice
	for _, m := range doc.Data {
		if p, ok := referenceEntry(m.ID, m.IsOpenWeight, m.Pricing); ok {
			out = append(out, referencePrice{ID: strings.TrimSpace(m.ID), Price: p})
		}
	}
	if len(out) == 0 {
		return nil, errors.New("the list has no usable price")
	}
	return out, nil
}

// referenceEntry is an entry's price per million tokens, false when it is not one to use: a variant (":batch",
// ":free"), an alias ("~vendor/…"), a model not stated closed-weight (an open-weight model's top-level price is the
// cheapest host's, not its maker's), no positive input and output price, or a negative one anywhere. The top-level
// prices are the default tier's ("overrides" for long prompts are not read). Google's input_cache_write is the cache's
// storage for five minutes, not a write price (Google charges a cache write as input), so a Google model's cache write
// is its input price.
func referenceEntry(id string, openWeight *bool, pricing map[string]json.RawMessage) (proto.ModelPrice, bool) {
	id = strings.TrimSpace(id)
	if id == "" || strings.ContainsAny(id, ": ") || strings.HasPrefix(id, "~") || openWeight == nil || *openWeight {
		return proto.ModelPrice{}, false
	}
	read := func(field string) (float64, bool) {
		raw, ok := pricing[field]
		if !ok {
			return 0, false
		}
		v, ok := perMillion(raw)
		return v, ok
	}
	fields := []string{"prompt", "completion", "input_cache_read", "input_cache_write", "input_cache_write_1h"}
	vals := make([]float64, len(fields))
	for i, f := range fields {
		v, ok := read(f)
		if ok && v < 0 {
			return proto.ModelPrice{}, false
		}
		vals[i] = v
	}
	if vals[0] <= 0 || vals[1] <= 0 {
		return proto.ModelPrice{}, false
	}
	p := proto.ModelPrice{Input: vals[0], Output: vals[1], CacheRead: positive(vals[2]),
		CacheWrite: positive(vals[3]), CacheWrite1h: positive(vals[4])}
	if strings.HasPrefix(strings.ToLower(id), "google/") {
		p.CacheWrite, p.CacheWrite1h = positive(p.Input), nil
	}
	return p, true
}

// perMillion reads a price per token (a JSON string or number) as USD per million tokens, rounded to 1e-6.
func perMillion(raw json.RawMessage) (float64, bool) {
	s := string(bytes.TrimSpace(raw))
	if unq, err := strconv.Unquote(s); err == nil {
		s = strings.TrimSpace(unq)
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return math.Round(v*1e12) / 1e6, true
}

func positive(v float64) *float64 {
	if v <= 0 {
		return nil
	}
	return &v
}

func usablePrice(p proto.ModelPrice) bool { return p.Input > 0 && p.Output > 0 }

func samePrice(a, b proto.ModelPrice) bool {
	eq := func(x, y *float64) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	return a.Input == b.Input && a.Output == b.Output && eq(a.CacheRead, b.CacheRead) &&
		eq(a.CacheWrite, b.CacheWrite) && eq(a.CacheWrite1h, b.CacheWrite1h)
}
