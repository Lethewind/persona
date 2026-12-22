package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	okxViewWait = 200 * time.Millisecond
	okxStaleFor = time.Hour
)

var errOKXViewPending = errors.New("OKX 行情刷新中")

type okxViewRead struct {
	done     chan struct{}
	symbols  []string
	waitTill time.Time
	quotes   map[string]Quote
	err      error
	redraw   bool
}

// A page or card can stop waiting while a single shared OKX quote read fills the cache.
func (p *plugin) startOKXViewRead(ctx context.Context, hub *pluginkit.Hub, o *okx, ids []string, fresh time.Duration) *okxViewRead {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.viewRead != nil {
		return o.viewRead
	}
	read := &okxViewRead{done: make(chan struct{}), symbols: ids, waitTill: time.Now().Add(okxViewWait)}
	o.viewRead = read
	go func() {
		// A bulk read can fetch both the spot and swap lists.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*okxRequestTimeout+time.Second)
		defer cancel()
		read.quotes, read.err = o.Quotes(ctx, ids, fresh)
		p.note(o, read.err)
		o.mu.Lock()
		redraw := read.redraw
		o.viewRead = nil
		close(read.done)
		o.mu.Unlock()
		if redraw && read.err == nil && hub != nil {
			if err := hub.Notify("ui.invalidate", struct{}{}); err != nil {
				p.logf("markets: ui.invalidate: %v", err)
			}
		}
	}()
	return read
}

// viewQuotes overlaps the OKX request with the other markets and caps the time the view spends waiting for it.
func (p *plugin) viewQuotes(ctx context.Context, hub *pluginkit.Hub, refs []Ref, fresh time.Duration) (map[Ref]Quote, map[string]error) {
	bySource := map[string][]string{}
	for _, r := range refs {
		if !slices.Contains(bySource[r.Source], r.Symbol) {
			bySource[r.Source] = append(bySource[r.Source], r.Symbol)
		}
	}
	out, errs := map[Ref]Quote{}, map[string]error{}
	record := func(id string, qs map[string]Quote, err error) {
		if err != nil {
			errs[id] = err
			return
		}
		for sym, q := range qs {
			out[Ref{id, sym}] = q
		}
	}

	var read *okxViewRead
	crypto, _ := p.srcs.get("okx").(*okx)
	if ids := bySource["okx"]; crypto != nil && len(ids) > 0 && len(bySource) > 1 && ctx.Err() == nil {
		slices.Sort(ids)
		read = p.startOKXViewRead(ctx, hub, crypto, ids, fresh)
	}
	for _, src := range p.srcs {
		id := src.ID()
		ids := bySource[id]
		if len(ids) == 0 || (id == "okx" && read != nil) {
			continue
		}
		qs, err := src.Quotes(ctx, ids, fresh)
		p.note(src, err)
		record(id, qs, err)
	}
	if read != nil {
		timer := time.NewTimer(time.Until(read.waitTill))
		defer timer.Stop()
		select {
		case <-read.done:
		case <-timer.C:
		case <-ctx.Done():
		}
		errs["okx"] = errOKXViewPending
		crypto.mu.Lock()
		select {
		case <-read.done:
			if slices.Equal(read.symbols, bySource["okx"]) {
				delete(errs, "okx")
				record("okx", read.quotes, read.err)
			}
		default:
			read.redraw = read.redraw || ctx.Err() == nil
		}
		crypto.mu.Unlock()
	}
	return out, errs
}

// cachedWatchQuotes is only for displaying the watchlist during an OKX refresh or failure.
func (o *okx) cachedWatchQuotes(ids []string) map[string]Quote {
	if len(ids) == 0 {
		return nil
	}
	singles, missing := make(map[string]cached, len(ids)), make(map[string]time.Time, len(ids))
	o.mu.Lock()
	for _, id := range ids {
		singles[id], missing[id] = o.cache[tickerPath(id)], o.missing[id]
	}
	bulk := []cached{o.cache[tickersPath("SPOT")], o.cache[tickersPath("SWAP")]}
	at := o.clock()
	o.mu.Unlock()

	usable := func(c cached) bool { return !c.at.IsZero() && at.Sub(c.at) < okxStaleFor }
	out := map[string]Quote{}
	for _, c := range bulk {
		if !usable(c) {
			continue
		}
		var tickers []okxTicker
		if json.Unmarshal(c.body, &tickers) != nil {
			continue
		}
		for _, t := range tickers {
			single, wanted := singles[t.InstID]
			if wanted && !c.at.Before(single.at) && !c.at.Before(missing[t.InstID]) {
				out[t.InstID] = t.quote()
				delete(singles, t.InstID)
			}
		}
	}
	for id, c := range singles {
		if !usable(c) || c.at.Before(missing[id]) {
			continue
		}
		var tickers []okxTicker
		if json.Unmarshal(c.body, &tickers) == nil && len(tickers) > 0 && tickers[0].InstID == id {
			out[id] = tickers[0].quote()
		}
	}
	for id, q := range out {
		if !(q.Last > 0) || math.IsInf(q.Last, 0) {
			delete(out, id)
		}
	}
	return out
}
