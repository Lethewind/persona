# AMap changelog

## 0.5.0

- **No standalone page.** The「高德地图」sidebar page (`nav_page`) and everything only it used are gone: its search,
  route, map and weather tabs, the in-page saved-place editor and one-tap commute, and the `ui.image` map pictures.
  Searching, routes, maps and weather stay with the eleven assistant tools, whose map cards in chat are unchanged
  ([#1518](https://github.com/nwverse/persona-extensions/issues/1518)).
- **The usage card stays.** `amap-card` still shows this month's counts per allowance group and any paused group
  (above the list in Settings › Extensions on the phone apps, on Overview on the web); it no longer opens a page. The
  connector status keeps its `本月已用：…` line.
- **Fixed places live in Settings.** `home`, `company` and `places` in 设置 › 扩展 › 高德地图 work as before. Places
  saved on the old page's 常用地点 tab (`places.json`) are still read, so the tools keep them; nothing writes that file
  any more, and a place with the same name in Settings replaces one.

## Earlier versions

- 0.4.1 (#1379): client data race fixed, page state normalized and bounded.
- 0.4.0 (#1062): interactive map cards (UI v12 `ComponentMap`) in chat and on the page.
- 0.3.1 (#1055): page search and route preview fixes, sturdier fixed places.
- 0.3.0 (#1036): fixed places in Settings and on the page, with one-tap commute.
- 0.2.0 (#1033): waypoints, distance, districts, input tips, static maps, the page and the usage card.
- 0.1.0 (#591): places, nearby search, geocoding, routes and weather.
