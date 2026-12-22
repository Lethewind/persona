package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

type artworkRecord struct {
	AppID uint32     `json:"appid"`
	Art   appArtwork `json:"artwork"`
}

func artworkPrefix(appID uint32) string {
	return "store_item_assets/steam/apps/" + appIDText(appID) + "/"
}

func checkedArtwork(appID uint32, art appArtwork) appArtwork {
	prefix := artworkPrefix(appID)
	if !strings.HasPrefix(art.HeaderPath, prefix) || !validStoreAssetPath(art.HeaderPath) {
		art.HeaderPath = ""
	}
	if !strings.HasPrefix(art.CapsulePath, prefix) || !validStoreAssetPath(art.CapsulePath) {
		art.CapsulePath = ""
	}
	for i, path := range art.ScreenshotPaths {
		if !validStoreScreenshotPath(appID, path) {
			art.ScreenshotPaths[i] = ""
		}
	}
	return art
}

func hashedCoverTarget(target string, appID uint32) bool {
	prefix := assetCDNBase + "/" + artworkPrefix(appID)
	return strings.HasPrefix(target, prefix) && strings.Contains(strings.TrimPrefix(target, prefix), "/")
}

func (p *imageProxy) syncLocked() {
	if epoch := p.disk.Generation(); epoch != p.epoch {
		p.epoch, p.artLoaded = epoch, false
		clear(p.artwork)
		clear(p.artworkInFlight)
		clear(p.artPending)
		clear(p.cache)
		clear(p.inFlight)
		p.artOrder, p.order, p.bytes = nil, nil, 0
	}
	if p.artLoaded {
		return
	}
	p.artLoaded = true
	var records []artworkRecord
	if raw := p.disk.Read(artworkFile, p.epoch); raw != nil && json.Unmarshal(raw, &records) == nil && len(records) <= artworkRegistryCap {
		for _, record := range records {
			if art := checkedArtwork(record.AppID, record.Art); record.AppID != 0 && art != (appArtwork{}) {
				p.putArtworkLocked(record.AppID, cachedArtwork{art: art})
			}
		}
	}
}

func (p *imageProxy) flushArtwork(context.Context) {
	p.mu.Lock()
	p.syncLocked()
	epoch := p.epoch
	var records []artworkRecord
	for _, id := range p.artOrder {
		if art := p.artwork[id].art; art != (appArtwork{}) {
			records = append(records, artworkRecord{id, art})
		}
	}
	p.mu.Unlock()
	if raw, err := json.Marshal(records); err == nil && len(records) > 0 {
		p.disk.Write(artworkFile, epoch, raw)
	}
}

func (p *imageProxy) recordArtwork(items map[uint32]appArtwork) {
	if p != nil {
		p.recordArtworkAt(items, p.disk.Generation())
	}
}

func (p *imageProxy) recordArtworkAt(items map[uint32]appArtwork, epoch uint64) {
	if len(items) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.syncLocked()
	if p.epoch != epoch {
		return
	}
	for id, art := range items {
		p.acceptArtworkLocked(id, art)
	}
}

func (p *imageProxy) acceptArtworkLocked(id uint32, art appArtwork) {
	if id == 0 {
		return
	}
	art = checkedArtwork(id, art)
	prior := p.artwork[id].art
	// An older list can still advertise a legacy flat path for a modern title.
	prefer := func(old, next string) string {
		if next == "" || hashedCoverTarget(assetCDNBase+"/"+old, id) && !hashedCoverTarget(assetCDNBase+"/"+next, id) {
			return old
		}
		return next
	}
	art.HeaderPath = prefer(prior.HeaderPath, art.HeaderPath)
	art.CapsulePath = prefer(prior.CapsulePath, art.CapsulePath)
	if art.ScreenshotPaths == ([maxStoreScreenshots]string{}) {
		art.ScreenshotPaths = prior.ScreenshotPaths
	}
	if art == prior {
		return
	}
	p.putArtworkLocked(id, cachedArtwork{art: art})
	p.artSave.Schedule(p.work.jobs(), p.flushArtwork)
	if art.HeaderPath != prior.HeaderPath && art.HeaderPath != standardHeaderPath(id) ||
		art.CapsulePath != prior.CapsulePath && art.CapsulePath != standardCapsulePath(id) {
		p.work.invalidate(invalidatePage)
	}
}

func (p *imageProxy) putArtworkLocked(id uint32, entry cachedArtwork) {
	if i := slices.Index(p.artOrder, id); i >= 0 {
		p.artOrder = slices.Delete(p.artOrder, i, i+1)
	} else if len(p.artOrder) == artworkRegistryCap {
		delete(p.artwork, p.artOrder[0])
		p.artOrder = p.artOrder[1:]
	}
	p.artOrder = append(p.artOrder, id)
	p.artwork[id] = entry
}

func (p *imageProxy) prewarmArtwork(ids []uint32, epoch uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.syncLocked()
	if p.epoch != epoch {
		return
	}
	for _, id := range ids {
		entry := p.artwork[id]
		if len(p.artPending) == storeBatchSize {
			break
		}
		if id != 0 && (entry.art.HeaderPath == "" || entry.art.CapsulePath == "") &&
			!p.now().Before(entry.retryAt) && p.artworkInFlight[id] == nil {
			p.artPending[id] = struct{}{}
		}
	}
	if len(p.artPending) > 0 {
		p.artPrewarm.Schedule(p.work.jobs(), p.runArtworkBatch)
	}
}

func (p *imageProxy) runArtworkBatch(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	p.mu.Lock()
	p.syncLocked()
	epoch := p.epoch
	flights := make(map[uint32]*artworkFlight, len(p.artPending))
	for id := range p.artPending {
		entry := p.artwork[id]
		if p.artworkInFlight[id] == nil && (entry.art.HeaderPath == "" || entry.art.CapsulePath == "") && !p.now().Before(entry.retryAt) {
			flight := &artworkFlight{done: make(chan struct{})}
			p.artworkInFlight[id], flights[id] = flight, flight
		}
	}
	clear(p.artPending)
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, coverFallbackTimeout)
	defer cancel()
	p.fetchArtwork(ctx, epoch, flights)
}

func (p *imageProxy) fallbackArtwork(ctx context.Context, c imageCandidates) appArtwork {
	p.mu.Lock()
	p.syncLocked()
	entry := p.artwork[c.appID]
	if c.epoch != p.epoch || p.now().Before(entry.retryAt) {
		p.mu.Unlock()
		return entry.art
	}
	if path := entry.art.path(c.capsule); path != "" && !slices.Contains(c.urls, assetCDNBase+"/"+path) {
		p.mu.Unlock()
		return entry.art
	}
	flight := p.artworkInFlight[c.appID]
	if flight != nil {
		p.mu.Unlock()
		select {
		case <-flight.done:
			return flight.art
		case <-ctx.Done():
			return appArtwork{}
		}
	}
	flight = &artworkFlight{done: make(chan struct{})}
	p.artworkInFlight[c.appID] = flight
	p.mu.Unlock()

	p.fetchArtwork(ctx, c.epoch, map[uint32]*artworkFlight{c.appID: flight})
	return flight.art
}

func (p *imageProxy) fetchArtwork(ctx context.Context, epoch uint64, flights map[uint32]*artworkFlight) {
	if len(flights) == 0 {
		return
	}
	var items map[uint32]storeBrowseItem
	select {
	case p.slots <- struct{}{}:
		client := steamClient{http: p.http}
		items, _ = client.browseStoreBatch(ctx, slices.Sorted(maps.Keys(flights)), defaultCountry, "english", storeDataRequest{Assets: true})
		<-p.slots
	case <-ctx.Done():
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.syncLocked()
	for id, flight := range flights {
		if epoch == p.epoch {
			if item := items[id]; item.Success == 1 && !item.Restricted {
				if art := resolveStoreArtwork(item.Assets); art != nil {
					p.acceptArtworkLocked(id, *art)
				}
			}
			entry := p.artwork[id]
			if ctx.Err() != context.Canceled {
				entry.retryAt = p.now().Add(coverMissTTL)
				p.putArtworkLocked(id, entry)
			}
			flight.art = entry.art
			delete(p.artworkInFlight, id)
		}
		close(flight.done)
	}
}

// A new official path changes the reference so the Hub and frontend can
// request the replacement even if they cached the old cover under its old ref.
func (p *imageProxy) applyArtwork(view *wire.View) {
	if p == nil || view == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.syncLocked()
	rewrite := func(ref *string) {
		kind, raw, _ := strings.Cut(*ref, ":")
		if kind != refAppHeader && kind != refAppCapsule {
			return
		}
		id, ok := parseStrictAppID(raw)
		if !ok {
			return
		}
		capsule := kind == refAppCapsule
		path := p.artwork[id].art.path(capsule)
		if path == "" || !capsule && path == standardHeaderPath(id) || capsule && path == standardCapsulePath(id) {
			return
		}
		sum := sha256.Sum256([]byte(path))
		*ref += fmt.Sprintf(":%x", sum[:8])
	}
	for i := range view.Sections {
		for j := range view.Sections[i].Items {
			component := &view.Sections[i].Items[j]
			if component.Src != nil {
				rewrite(&component.Src.Ref)
			}
			if component.Thumbnail != nil {
				rewrite(&component.Thumbnail.Ref)
			}
			for k := range component.Tiles {
				if image := component.Tiles[k].Image; image != nil {
					rewrite(&image.Ref)
				}
			}
		}
	}
}
