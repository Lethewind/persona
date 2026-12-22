package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/cache"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (p *imageProxy) serve(ctx context.Context, ref string) (*wire.UIImage, error) {
	candidates, ok := p.resolveCandidates(ref)
	if !ok {
		return nil, invalid("Invalid Steam image reference.")
	}
	key := candidates.cacheKey(candidates.urls[0])
	name := cache.KeyedName(imageCacheDir, key)
	p.mu.Lock()
	p.syncLocked()
	if entry, ok := p.cachedLocked(key); ok && candidates.epoch == p.epoch {
		p.refreshImageLocked(key, candidates, entry)
		p.mu.Unlock()
		p.disk.Touch(name, candidates.epoch)
		return p.imageAnswer(entry)
	}
	if flight := p.inFlight[key]; flight != nil {
		p.mu.Unlock()
		select {
		case <-flight.done:
			return flight.img, flight.err
		case <-ctx.Done():
			return nil, &ext.Error{Code: string(sanitizeError(ctx.Err())), Message: "Steam artwork request was canceled."}
		}
	}
	flight := &imageFlight{done: make(chan struct{})}
	if candidates.epoch == p.epoch {
		p.inFlight[key] = flight
	}
	p.mu.Unlock()

	entry := p.readDiskImage(name, candidates.epoch)
	if len(entry.data) == 0 {
		entry = p.loadImage(ctx, candidates)
	} else {
		p.mu.Lock()
		if candidates.epoch == p.epoch {
			p.putCachedLocked(key, entry)
		}
		p.mu.Unlock()
	}
	img, err := p.finishImage(key, flight, entry)
	p.mu.Lock()
	if cached, ok := p.cache[key]; ok && p.epoch == candidates.epoch {
		p.refreshImageLocked(key, candidates, cached)
	}
	p.mu.Unlock()
	return img, err
}

func (p *imageProxy) imageAnswer(entry cachedImage) (*wire.UIImage, error) {
	if entry.miss != nil {
		return nil, entry.miss
	}
	remaining := max(0, int((imageCacheTTL - p.now().Sub(entry.fetchedAt)).Seconds()))
	return ext.Image(entry.mime, entry.data, min(remaining, imageMaxAge)), nil
}

func (p *imageProxy) finishImage(key string, flight *imageFlight, entry cachedImage) (*wire.UIImage, error) {
	img, err := p.imageAnswer(entry)
	p.mu.Lock()
	flight.img, flight.err = img, err
	if p.inFlight[key] == flight {
		delete(p.inFlight, key)
	}
	close(flight.done)
	p.mu.Unlock()
	return img, err
}

func (p *imageProxy) refreshImageLocked(key string, candidates imageCandidates, old cachedImage) {
	now := p.now()
	if old.miss != nil || now.Sub(old.fetchedAt) < imageCacheTTL || now.Before(old.retryAt) || p.inFlight[key] != nil {
		return
	}
	flight := &imageFlight{done: make(chan struct{})}
	if p.work.jobs().Start(func(ctx context.Context) {
		entry, updatedKey := p.fetchImage(ctx, candidates)
		if entry.miss == nil {
			p.saveImage(updatedKey, candidates.epoch, entry)
			if !bytes.Equal(old.data, entry.data) || updatedKey != key {
				p.work.invalidate(invalidatePage | invalidateSummary)
			}
		} else {
			p.mu.Lock()
			if current, ok := p.cache[key]; ok && current.fetchedAt == old.fetchedAt && candidates.epoch == p.epoch {
				current.retryAt = p.now().Add(coverMissTTL)
				p.cache[key] = current
			}
			p.mu.Unlock()
			entry = old
		}
		p.finishImage(key, flight, entry)
	}) {
		p.inFlight[key] = flight
	}
}

func (p *imageProxy) readDiskImage(name string, epoch uint64) cachedImage {
	raw := p.disk.Read(name, epoch)
	if len(raw) <= 8 {
		return cachedImage{}
	}
	at := time.Unix(0, int64(binary.BigEndian.Uint64(raw)))
	entry := cachedImage{fetchedAt: at}
	if !p.imageUsable(entry) {
		p.disk.Remove(name, epoch)
		return cachedImage{}
	}
	checked, err := wire.CheckImage(ext.Image("", raw[8:], 0))
	if err != nil {
		p.disk.Remove(name, epoch)
		return cachedImage{}
	}
	entry.data, entry.mime = checked.Data, checked.Mime
	return entry
}

func (p *imageProxy) fetchImage(ctx context.Context, candidates imageCandidates) (cachedImage, string) {
	fetchCtx, cancel := context.WithTimeout(ctx, imageReadTimeout)
	defer cancel()
	entry, key := p.fetchCandidates(fetchCtx, candidates)
	entry.fetchedAt = p.now()
	return entry, key
}

func (p *imageProxy) loadImage(ctx context.Context, candidates imageCandidates) cachedImage {
	entry, key := p.fetchImage(ctx, candidates)
	if key != "" {
		p.saveImage(key, candidates.epoch, entry)
	}
	return entry
}

func (p *imageProxy) saveImage(key string, epoch uint64, entry cachedImage) {
	if entry.miss == nil {
		raw := make([]byte, 8, 8+len(entry.data))
		binary.BigEndian.PutUint64(raw, uint64(entry.fetchedAt.UnixNano()))
		raw = append(raw, entry.data...)
		p.disk.Write(cache.KeyedName(imageCacheDir, key), epoch, raw)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.syncLocked()
	if epoch == p.epoch {
		p.putCachedLocked(key, entry)
	}
}

func (p *imageProxy) imageUsable(entry cachedImage) bool {
	ttl := imageCacheTTL
	if entry.miss != nil {
		ttl = coverMissTTL
	} else if p.work != nil {
		ttl += maxStaleAge
	}
	age := p.now().Sub(entry.fetchedAt)
	return age >= 0 && age < ttl
}

func (p *imageProxy) cachedLocked(key string) (cachedImage, bool) {
	entry, ok := p.cache[key]
	if ok {
		if p.imageUsable(entry) {
			p.touchLocked(key)
			return entry, true
		}
		p.removeLocked(key)
	}
	return cachedImage{}, false
}

func (p *imageProxy) putCachedLocked(key string, entry cachedImage) {
	p.removeLocked(key)
	for len(p.order) > 0 && (len(p.cache) >= imageCacheMaxItems || p.bytes+len(entry.data) > imageCacheMaxBytes) {
		p.removeLocked(p.order[0])
	}
	p.cache[key] = entry
	p.order = append(p.order, key)
	p.bytes += len(entry.data)
}

func (p *imageProxy) removeLocked(key string) {
	if entry, ok := p.cache[key]; ok {
		p.bytes -= len(entry.data)
		delete(p.cache, key)
	}
	if i := slices.Index(p.order, key); i >= 0 {
		p.order = slices.Delete(p.order, i, i+1)
	}
}

func (p *imageProxy) touchLocked(key string) {
	if i := slices.Index(p.order, key); i >= 0 && i < len(p.order)-1 {
		p.order = append(slices.Delete(p.order, i, i+1), key)
	}
}
