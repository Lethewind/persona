package main

import (
	"bytes"
	"image/color"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/cache"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestStoreScreenshotImagePersistsAndAppearsInStorage(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	path := artworkPrefix(firstApp) + "hash/ss_gallery.600x338.jpg"
	jpeg := syntheticJPEG(t, 20, 10, color.RGBA{R: 120, G: 80, B: 130, A: 255})
	cdn := newFakeCDN(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+path || r.URL.RawQuery != "" || r.Header.Get("X-Test-Original-Host") != assetCDNHost {
			t.Error("screenshot must be fetched from the fixed CDN path")
		}
		_, _ = w.Write(jpeg)
	})
	client := steamImageClient(f, cdn)
	dir := t.TempDir()
	now, _ := syntheticClock()
	first := &app{}
	startCacheHost(t, first, client, "", dir, `{}`, now)
	first.images.recordArtwork(map[uint32]appArtwork{
		firstApp: {ScreenshotPaths: [maxStoreScreenshots]string{path}},
	})
	ref := appScreenshotRef(firstApp, path)
	checkImage := func(p *imageProxy) {
		t.Helper()
		img, err := p.serve(t.Context(), ref)
		if err != nil {
			t.Fatal(err)
		}
		checked, err := wire.CheckImage(img)
		if err != nil || !bytes.Equal(checked.Data, jpeg) {
			t.Fatalf("wrong screenshot from image proxy: %v", err)
		}
	}
	checkImage(first.images)
	first.work.Close()

	second := &app{}
	startCacheHost(t, second, client, "", dir, `{}`, now)
	checkImage(second.images)
	usage := second.storageBreakdown()
	if cdn.hit(assetCDNHost, "/"+path) != 1 || usage.CacheLimitBytes != 256<<20 ||
		usage.Cache[imageCacheDir] != (storagePart{Bytes: int64(len(jpeg) + 8), Files: 1, Items: 1}) ||
		usage.Cache[artworkCacheGroup].Items != 1 || usage.CacheBytes != usage.Cache[imageCacheDir].Bytes+usage.Cache[artworkCacheGroup].Bytes {
		t.Fatalf("screenshot should reuse the persisted artwork index and image cache: %+v", usage)
	}
	if err := second.clearCache(); err != nil {
		t.Fatal(err)
	}
	if _, ok := second.images.resolveCandidates(ref); ok || second.storageBreakdown().CacheBytes != 0 {
		t.Fatal("cache clear should remove screenshot registrations and bytes")
	}
}

func TestStoreScreenshotRejectsUnsafeAndUnregisteredPaths(t *testing.T) {
	path := artworkPrefix(firstApp) + "ss_gallery.jpg"
	for _, raw := range []string{
		"https://example.invalid/" + path,
		"https://shared.fastly.steamstatic.com.example.invalid/" + path,
		"https://" + assetCDNHost + ":443/" + path,
		"https://user@" + assetCDNHost + "/" + path,
		"http://" + assetCDNHost + "/" + path,
		assetCDNBase + "/prefix/" + path,
		assetCDNBase + "/" + artworkPrefix(secondApp) + "ss_gallery.jpg",
		assetCDNBase + "/" + artworkPrefix(firstApp) + "%2e%2e/ss_gallery.jpg",
		assetCDNBase + "/" + artworkPrefix(firstApp) + "ss_gallery.svg",
	} {
		if candidate := extractStoreScreenshotPath(firstApp, raw); candidate != "" {
			t.Errorf("accepted unsafe screenshot URL %q: %q", raw, candidate)
		}
	}
	p := newImageProxy(nil, time.Now)
	p.recordArtwork(map[uint32]appArtwork{
		firstApp: {ScreenshotPaths: [maxStoreScreenshots]string{path, "../ss_bad.jpg"}},
	})
	for _, ref := range []string{
		appScreenshotRef(firstApp, artworkPrefix(firstApp)+"ss_unregistered.jpg"),
		refAppScreenshot + ":" + appIDText(firstApp) + ":" + path,
		strings.Replace(appScreenshotRef(firstApp, path), appIDText(firstApp), appIDText(secondApp), 1),
	} {
		if _, ok := p.resolveCandidates(ref); ok {
			t.Errorf("accepted unregistered screenshot ref %q", ref)
		}
	}
	if art := p.artwork[firstApp].art; art.ScreenshotPaths[1] != "" {
		t.Fatalf("invalid path escaped artwork registration: %+v", art)
	}
}

func TestScreenshotsShareDiskLRUWithCoversAndData(t *testing.T) {
	jpeg := syntheticJPEG(t, 20, 10, color.RGBA{G: 125, A: 255})
	cdn := newFakeCDN(t, time.Second, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(jpeg)
	})
	p := newImageProxy(cdn.client, time.Now)
	p.disk = newCacheDisk(t.TempDir(), int64(len(jpeg)+8))
	p.disk.Write("profile.json", p.disk.Generation(), []byte("old cached data"))
	path := artworkPrefix(firstApp) + "ss_gallery.jpg"
	p.recordArtwork(map[uint32]appArtwork{firstApp: {ScreenshotPaths: [maxStoreScreenshots]string{path}}})
	ref := appScreenshotRef(firstApp, path)
	if _, err := p.serve(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	if parts := cacheBreakdown(p.disk); parts[accountCacheGroup].Files != 0 || parts[imageCacheDir].Files != 1 {
		t.Fatalf("screenshot did not use the shared disk budget: %+v", parts)
	}
	if _, err := p.serve(t.Context(), appHeaderRef(firstApp)); err != nil {
		t.Fatal(err)
	}
	screenshotKey := cache.KeyedName(imageCacheDir, ref+"/"+assetCDNBase+"/"+path)
	if p.disk.Read(screenshotKey, p.disk.Generation()) != nil || cacheBreakdown(p.disk)[imageCacheDir].Files != 1 {
		t.Fatal("the newer cover should evict the screenshot from the shared disk cache")
	}
}
