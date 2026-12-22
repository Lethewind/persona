# AMap (高德地图)

Places, routes, distance matrix, districts, input tips, map cards in chat (`ComponentMap` in the tools' `tool_views`), static map PNGs, fixed places and weather in China for Persona, as eleven read-only assistant tools and a card with this month's usage (`overview_card`: above the list in Settings › Extensions on the phone apps, on Overview on the web), powered by the AMap Web Service API with your own key. Fixed places (`家` / `home`, `公司` / `company`, and custom places) are configured in Extension Settings for direct assistant questions like「现在回家要多久」. The assistant can search places and autocomplete names, show what is nearby (distance, phone, opening hours, rating, cost), turn an address into coordinates and back, look up Chinese administrative districts, plan driving (with waypoints), walking, cycling, e-bike and public transport routes with real decoded polylines (distance, time, tolls, taxi fare estimate, lines and stops), compare distances and travel times from multiple origins to a destination, render static map PNGs (markers, paths and live traffic), and read a Chinese city's or fixed place's weather. Coordinates in and out are WGS-84, like Persona's phone location and saved places. Answers are cached and paced, and a used-up allowance pauses its group and says so. Version 0.5.0 removed the standalone「高德地图」page; see the [changelog](CHANGELOG.md).

- [Extension guide, key and quota](../../docs/extensions/amap.md)
- [Installation](../../docs/installation.md)
- [Development and tests](../../docs/development.md)
- [Manifest](persona-extension.json)

```sh
go -C extensions/amap test -race -count=1 ./...
scripts/package.sh amap
```

The tests run against a fake AMap (`fake_test.go`) with scrubbed recordings of public landmarks and need no network or key.
