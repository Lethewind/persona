// Weather Studio — Privileged Rich WebUI v2 frontend for Persona Weather extension.

import {
  copySummaryText,
  invokeRefresh,
  querySnapshot,
  subscribeInvalidate,
  subscribeTheme,
} from "./bridge.js";
import { buildTempRangeBar, computeWeekTempBounds, renderHourlyChart } from "./charts.js";
import {
  createMiniWeatherIcon,
  createUiIcon,
  createWeatherIllustration,
  weatherMood,
} from "./icons.js";

const rootEl = document.getElementById("app");
const toastEl = document.getElementById("toast");

const state = {
  loading: true,
  refreshing: false,
  copied: false,
  error: "",
  selectedCity: "",
  activeHourIndex: 0,
  snapshot: null,
  theme: { dark: false, vars: {} },
};

let toastTimer = null;
let copyTimer = null;

function el(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined && text !== null) node.textContent = String(text);
  return node;
}

function fmtVal(v) {
  if (v === undefined || v === null || Number.isNaN(v)) return "--";
  return Number.isInteger(v) ? String(v) : v.toFixed(1).replace(/\.0$/, "");
}

function showToast(message) {
  if (!message) return;
  toastEl.textContent = message;
  toastEl.classList.add("is-visible");
  if (toastTimer) clearTimeout(toastTimer);
  toastTimer = setTimeout(() => {
    toastEl.classList.remove("is-visible");
  }, 2400);
}

function uvToneClass(uv) {
  if (uv === undefined || uv === null) return "tone-neutral";
  if (uv < 3) return "tone-good";
  if (uv < 6) return "tone-warn";
  return "tone-bad";
}

function aqiToneClass(tone) {
  if (tone === "good" || tone === "fair") return "tone-good";
  if (tone === "moderate") return "tone-warn";
  if (tone === "poor" || tone === "very_poor" || tone === "extreme") return "tone-bad";
  return "tone-neutral";
}

function buildSkeleton() {
  const frag = document.createDocumentFragment();

  const topbar = el("div", "skel-topbar");
  const pills = el("div", "skel-block");
  pills.style.width = "220px";
  pills.style.height = "38px";
  const actions = el("div", "skel-block");
  actions.style.width = "190px";
  actions.style.height = "38px";
  topbar.append(pills, actions);
  frag.appendChild(topbar);

  const grid = el("div", "bento-grid");

  const hero = el("section", "card span-5 skel-hero");
  const h1 = el("div", "skel-block");
  h1.style.width = "46%";
  h1.style.height = "26px";
  const h2 = el("div", "skel-block");
  h2.style.width = "38%";
  h2.style.height = "62px";
  const hGrid = el("div", "hero-metrics");
  for (let i = 0; i < 6; i += 1) {
    const tile = el("div", "skel-block");
    tile.style.height = "58px";
    hGrid.appendChild(tile);
  }
  hero.append(h1, h2, hGrid);

  const chart = el("section", "card span-7 skel-chart");
  const c1 = el("div", "skel-block");
  c1.style.width = "32%";
  c1.style.height = "18px";
  const c2 = el("div", "skel-block");
  c2.style.width = "100%";
  c2.style.height = "46px";
  const c3 = el("div", "skel-block");
  c3.style.width = "100%";
  c3.style.height = "190px";
  chart.append(c1, c2, c3);

  const daily = el("section", "card span-7 skel-daily");
  const dHead = el("div", "skel-block");
  dHead.style.width = "26%";
  dHead.style.height = "18px";
  daily.appendChild(dHead);
  for (let i = 0; i < 6; i += 1) {
    const row = el("div", "skel-block");
    row.style.height = "34px";
    daily.appendChild(row);
  }

  const air = el("section", "card span-5 skel-air");
  const a1 = el("div", "skel-block");
  a1.style.width = "35%";
  a1.style.height = "18px";
  const a2 = el("div", "skel-block");
  a2.style.width = "52%";
  a2.style.height = "44px";
  const a3 = el("div", "skel-block");
  a3.style.height = "68px";
  const a4 = el("div", "skel-block");
  a4.style.height = "90px";
  air.append(a1, a2, a3, a4);

  grid.append(hero, chart, daily, air);
  frag.appendChild(grid);
  return frag;
}

function buildErrorView() {
  const card = el("section", "card error-card");
  const iconWrap = el("div", "error-icon-wrap");
  iconWrap.appendChild(createUiIcon("alert", 24));
  const title = el("h2", "error-title", "暂时无法加载天气数据");
  const desc = el("p", "error-desc", state.error || "请检查网络连接或稍后重试。");
  const retryBtn = el("button", "btn btn-primary");
  retryBtn.type = "button";
  const iconSpan = el("span", "btn-icon");
  iconSpan.appendChild(createUiIcon("refresh", 15));
  retryBtn.append(iconSpan, el("span", "", "重新加载"));
  retryBtn.addEventListener("click", () => {
    handleRefreshClick(state.selectedCity);
  });
  card.append(iconWrap, title, desc, retryBtn);
  return card;
}

function buildTopbar(snap) {
  const bar = el("header", "topbar");
  const stripWrap = el("div", "city-strip-wrap");
  const strip = el("div", "city-strip");
  strip.setAttribute("role", "group");
  strip.setAttribute("aria-label", "已配置城市");

  const cities = Array.isArray(snap.cities) && snap.cities.length > 0
    ? snap.cities
    : [{ name: snap.city?.name || "上海", selected: true }];

  for (const item of cities) {
    const btn = el("button", "city-pill");
    btn.type = "button";
    btn.setAttribute("aria-pressed", item.selected ? "true" : "false");
    btn.dataset.city = item.name;
    if (item.selected) {
      btn.appendChild(el("span", "city-pill-dot"));
    }
    btn.appendChild(el("span", "", item.name));
    btn.addEventListener("click", () => {
      if (item.name === snap.city?.name && !state.error) return;
      handleCitySwitchClick(item.name);
    });
    strip.appendChild(btn);
  }
  stripWrap.appendChild(strip);

  const actions = el("div", "action-bar");

  if (snap.updated_display) {
    const badge = el("div", "updated-badge mono");
    badge.append(el("span", "updated-dot"), el("span", "", `更新于 ${snap.updated_display}`));
    actions.appendChild(badge);
  }

  const copyBtn = el("button", "btn");
  copyBtn.type = "button";
  copyBtn.dataset.action = "copy";
  const copyIcon = el("span", "btn-icon");
  copyIcon.appendChild(createUiIcon(state.copied ? "check" : "copy", 15));
  copyBtn.append(copyIcon, el("span", "", state.copied ? "已复制" : "复制摘要"));
  copyBtn.addEventListener("click", () => {
    handleCopyClick(snap.summary_text || "");
  });

  const refreshBtn = el("button", "btn");
  refreshBtn.type = "button";
  refreshBtn.dataset.action = "refresh";
  refreshBtn.disabled = state.refreshing;
  const refIcon = el("span", state.refreshing ? "btn-icon is-spinning" : "btn-icon");
  refIcon.appendChild(createUiIcon("refresh", 15));
  refreshBtn.append(refIcon, el("span", "", state.refreshing ? "刷新中" : "刷新"));
  refreshBtn.addEventListener("click", () => {
    handleRefreshClick(snap.city?.name || state.selectedCity);
  });

  actions.append(copyBtn, refreshBtn);
  bar.append(stripWrap, actions);
  return bar;
}

function buildMetricTile(iconName, label, valueText, extraNode, subText) {
  const tile = el("div", "metric-tile");
  const head = el("div", "metric-label");
  head.append(createUiIcon(iconName, 13), el("span", "", label));
  const valRow = el("div", "metric-value-row");
  valRow.appendChild(el("span", "metric-value tabular", valueText));
  if (extraNode) valRow.appendChild(extraNode);
  tile.append(head, valRow);
  if (subText) {
    tile.appendChild(el("div", "metric-sub tabular", subText));
  }
  return tile;
}

function buildHeroCard(snap) {
  const cur = snap.current || {};
  const units = snap.units || { temperature_label: "°C", wind_label: "km/h", pressure_label: "hPa" };
  const isDay = cur.is_day !== false;

  const card = el("section", "card span-5 hero-card");
  card.dataset.mood = weatherMood(cur.weather_code);

  const top = el("div", "hero-top");
  const loc = el("div", "hero-location");
  loc.appendChild(el("h1", "hero-city", snap.city?.name || "未知城市"));

  const meta = el("div", "hero-meta");
  if (cur.observed_display) {
    meta.appendChild(el("span", "mono", `实况 ${cur.observed_display}`));
  }
  if (snap.city?.timezone) {
    meta.appendChild(el("span", "mono", snap.city.timezone));
  }
  loc.appendChild(meta);

  const emblem = el("div", "hero-emblem");
  emblem.appendChild(createWeatherIllustration(cur.weather_code, isDay, 84));
  top.append(loc, emblem);

  const tempRow = el("div", "hero-temp-row");
  const tempGroup = el("div", "hero-temp-group");
  tempGroup.append(
    el("span", "hero-temp tabular", fmtVal(cur.temperature)),
    el("span", "hero-unit", units.temperature_label)
  );

  const condStack = el("div", "hero-condition-stack");
  condStack.appendChild(el("div", "hero-condition", cur.weather_label || "未知"));
  if (typeof cur.today_low === "number" && typeof cur.today_high === "number") {
    const range = el("div", "hero-range tabular");
    range.append(
      el("span", "", `最低 ${fmtVal(cur.today_low)}${units.temperature_label}`),
      el("span", "", "·"),
      el("span", "", `最高 ${fmtVal(cur.today_high)}${units.temperature_label}`)
    );
    condStack.appendChild(range);
  }
  tempRow.append(tempGroup, condStack);

  // Core 6 metrics grid
  const metrics = el("div", "hero-metrics");

  const apparentText = typeof cur.apparent_temperature === "number"
    ? `${fmtVal(cur.apparent_temperature)}${units.temperature_label}`
    : "--";
  metrics.appendChild(buildMetricTile("thermo", "体感温度", apparentText));

  const humText = typeof cur.humidity === "number" ? `${fmtVal(cur.humidity)}%` : "--";
  const humTile = buildMetricTile("droplet", "相对湿度", humText);
  if (typeof cur.humidity === "number") {
    const track = el("div", "humidity-track");
    const fill = el("div", "humidity-fill");
    fill.style.width = `${Math.max(0, Math.min(100, cur.humidity))}%`;
    track.appendChild(fill);
    humTile.appendChild(track);
  }
  metrics.appendChild(humTile);

  const windText = typeof cur.wind_speed === "number"
    ? cur.wind_speed > 0
      ? `${fmtVal(cur.wind_speed)} ${units.wind_label}`
      : "无风"
    : "--";
  let compassNode = null;
  if (typeof cur.wind_direction_deg === "number") {
    compassNode = el("span", "wind-compass");
    const arrow = createUiIcon("arrow-up", 12);
    arrow.style.transform = `rotate(${Math.round(cur.wind_direction_deg)}deg)`;
    compassNode.appendChild(arrow);
    compassNode.title = `${cur.wind_direction_label || "风向"} ${Math.round(cur.wind_direction_deg)}°`;
  }
  metrics.appendChild(
    buildMetricTile("wind", "风速风向", windText, compassNode, cur.wind_direction_label || "")
  );

  const uvText = typeof cur.uv_index === "number" ? fmtVal(cur.uv_index) : "--";
  const uvBadge = cur.uv_level ? el("span", `tone-pill ${uvToneClass(cur.uv_index)}`, cur.uv_level) : null;
  metrics.appendChild(buildMetricTile("sun", "紫外线", uvText, uvBadge));

  const pressText = typeof cur.pressure_hpa === "number"
    ? `${fmtVal(cur.pressure_hpa)} ${units.pressure_label}`
    : "--";
  metrics.appendChild(buildMetricTile("gauge", "气压", pressText));

  const sunText = cur.sunrise && cur.sunset ? `${cur.sunrise} / ${cur.sunset}` : "--";
  metrics.appendChild(buildMetricTile("sunrise", "日出 / 日落", sunText));

  card.append(top, tempRow, metrics);
  return card;
}

function buildHourlyInspectBar(hour, units) {
  const bar = el("div", "hourly-inspect");
  bar.dataset.role = "hourly-inspect";

  const main = el("div", "hourly-inspect-main");
  main.append(
    el("span", "hourly-inspect-time mono", hour.label || hour.short_label || "--:--"),
    createMiniWeatherIcon(hour.weather_code, 22),
    el("span", "hourly-inspect-temp tabular", `${fmtVal(hour.temperature)}${units.temperature_label}`),
    el("span", "hourly-inspect-desc", hour.weather_label || "")
  );

  const pills = el("div", "hourly-inspect-pills");
  if (typeof hour.precip_probability === "number") {
    pills.appendChild(
      el(
        "span",
        `tone-pill tabular ${hour.precip_probability >= 40 ? "tone-accent" : "tone-neutral"}`,
        `降水 ${fmtVal(hour.precip_probability)}%`
      )
    );
  }
  if (typeof hour.uv_index === "number") {
    pills.appendChild(
      el("span", `tone-pill tabular ${uvToneClass(hour.uv_index)}`, `UV ${fmtVal(hour.uv_index)}`)
    );
  }

  bar.append(main, pills);
  return bar;
}

function buildHourlyCard(snap) {
  const hours = Array.isArray(snap.hourly) ? snap.hourly : [];
  const units = snap.units || { temperature_label: "°C" };
  const card = el("section", "card span-7 hourly-card");

  const header = el("div", "card-header");
  const title = el("h2", "card-title");
  title.append(createUiIcon("clock", 14), el("span", "", "未来 24 小时温雨曲线"));
  header.append(title, el("span", "card-subtitle", "悬停或点击时段查看逐时读数"));
  card.appendChild(header);

  const inspectSlot = el("div", "");
  const chartWrap = el("div", "hourly-chart-wrap");

  function updateHourlyVisuals(idx) {
    state.activeHourIndex = idx;
    if (hours.length > 0) {
      const clamped = Math.max(0, Math.min(idx, hours.length - 1));
      inspectSlot.replaceChildren(buildHourlyInspectBar(hours[clamped], units));
    } else {
      inspectSlot.replaceChildren();
    }
    chartWrap.replaceChildren(
      renderHourlyChart({
        hours,
        tempUnit: units.temperature_label,
        activeIndex: state.activeHourIndex,
        onSelect: (nextIdx) => {
          if (nextIdx !== state.activeHourIndex) {
            updateHourlyVisuals(nextIdx);
          }
        },
      })
    );
  }

  updateHourlyVisuals(state.activeHourIndex);
  card.append(inspectSlot, chartWrap);

  const legend = el("div", "hourly-legend");
  const group = el("div", "legend-group");
  const itemT = el("span", "legend-item");
  itemT.append(el("span", "legend-swatch-line"), el("span", "", `气温 (${units.temperature_label})`));
  const itemP = el("span", "legend-item");
  itemP.append(el("span", "legend-swatch-bar"), el("span", "", "降水概率 (%)"));
  group.append(itemT, itemP);
  legend.append(group, el("span", "mono", `${hours.length}h`));
  card.appendChild(legend);

  return card;
}

function buildDailyCard(snap) {
  const daily = Array.isArray(snap.daily) ? snap.daily : [];
  const units = snap.units || { temperature_label: "°C" };
  const bounds = computeWeekTempBounds(daily);

  const card = el("section", "card span-7");
  const header = el("div", "card-header");
  const title = el("h2", "card-title");
  title.append(createUiIcon("calendar", 14), el("span", "", "7 天预报"));
  const subText = Number.isFinite(bounds.min) && daily.length > 0
    ? `周温差 ${fmtVal(bounds.min)}° ~ ${fmtVal(bounds.max)}°`
    : "";
  header.append(title, el("span", "card-subtitle tabular", subText));
  card.appendChild(header);

  if (daily.length === 0) {
    card.appendChild(el("div", "air-empty", "暂无未来 7 天天气预报"));
    return card;
  }

  const list = el("div", "daily-list");
  daily.forEach((d, idx) => {
    const row = el("div", "daily-row");

    const dayCol = el("div", "daily-day");
    dayCol.appendChild(el("span", "daily-day-name", d.label || d.weekday || "--"));
    if (d.date_short) {
      dayCol.appendChild(el("span", "daily-day-date mono", d.date_short));
    }

    const condCol = el("div", "daily-cond");
    condCol.append(
      createMiniWeatherIcon(d.weather_code, 22),
      el("span", "daily-cond-label", d.weather_label || "")
    );

    const hasPrecip = typeof d.precip_probability === "number" && d.precip_probability > 0;
    const precipCol = el(
      "span",
      hasPrecip ? "daily-precip tabular" : "daily-precip tabular is-dry",
      typeof d.precip_probability === "number" ? `${fmtVal(d.precip_probability)}%` : "--"
    );

    const lowCol = el("span", "daily-temp-low tabular", `${fmtVal(d.low)}°`);
    const barCol = buildTempRangeBar(d, bounds, snap.current?.temperature, idx === 0);
    const highCol = el("span", "daily-temp-high tabular", `${fmtVal(d.high)}°`);

    row.append(dayCol, condCol, precipCol, lowCol, barCol, highCol);
    list.appendChild(row);
  });

  card.appendChild(list);
  return card;
}

function buildAirAndPollenCard(snap) {
  const air = snap.air || {};
  const pollen = snap.pollen || {};

  const card = el("section", "card span-5 air-card");

  const topSection = el("div", "");
  topSection.style.display = "flex";
  topSection.style.flexDirection = "column";
  topSection.style.gap = "14px";

  const header = el("div", "card-header");
  header.style.marginBottom = "0";
  const title = el("h2", "card-title");
  title.append(createUiIcon("wind", 14), el("span", "", "空气质量与花粉"));
  header.append(title, el("span", "card-subtitle", "EAQI · CAMS"));
  topSection.appendChild(header);

  if (air.error) {
    topSection.appendChild(el("div", "air-empty", `空气质量暂不可用：${air.error}`));
  } else if (!air.available) {
    topSection.appendChild(el("div", "air-empty", "当前城市暂无空气质量监测数据"));
  } else {
    const airHero = el("div", "air-hero");
    const scoreGroup = el("div", "air-score-group");
    scoreGroup.appendChild(
      el("span", "air-score tabular", typeof air.european_aqi === "number" ? String(Math.round(air.european_aqi)) : "--")
    );
    if (air.aqi_level) {
      scoreGroup.appendChild(el("span", `tone-pill ${aqiToneClass(air.aqi_tone)}`, air.aqi_level));
    }
    airHero.append(scoreGroup, el("span", "card-subtitle", "欧洲空气质量指数"));
    topSection.appendChild(airHero);

    // 6-band EAQI spectrum bar
    const scale = el("div", "air-scale");
    const scaleTrack = el("div", "air-scale-track");
    const segs = el("div", "air-scale-segments");
    for (let i = 1; i <= 6; i += 1) {
      segs.appendChild(el("span", `air-seg air-seg-${i}`));
    }
    scaleTrack.appendChild(segs);
    if (typeof air.european_aqi === "number") {
      const pct = Math.max(2, Math.min(98, (air.european_aqi / 120) * 100));
      const marker = el("div", "air-scale-marker");
      marker.style.left = `${pct.toFixed(1)}%`;
      scaleTrack.appendChild(marker);
    }
    scale.appendChild(scaleTrack);
    const labels = el("div", "air-scale-labels mono");
    labels.append(el("span", "", "0 优"), el("span", "", "40 一般"), el("span", "", "80 很差"), el("span", "", "100+"));
    scale.appendChild(labels);
    topSection.appendChild(scale);

    // PM2.5 & PM10
    const pmGrid = el("div", "air-metrics-grid");
    const pm25Badge = air.pm2_5_level ? el("span", "tone-pill tone-neutral", air.pm2_5_level) : null;
    pmGrid.appendChild(
      buildMetricTile(
        "droplet",
        "PM2.5",
        typeof air.pm2_5 === "number" ? `${fmtVal(air.pm2_5)} µg/m³` : "--",
        pm25Badge
      )
    );
    pmGrid.appendChild(
      buildMetricTile(
        "gauge",
        "PM10",
        typeof air.pm10 === "number" ? `${fmtVal(air.pm10)} µg/m³` : "--"
      )
    );
    topSection.appendChild(pmGrid);

    if (Array.isArray(air.hourly) && air.hourly.length > 0) {
      const strip = el("div", "air-trend-strip");
      for (const h of air.hourly.slice(0, 5)) {
        const chip = el("div", "air-trend-chip");
        chip.append(
          el("span", "air-trend-time mono", h.label || ""),
          el("span", "air-trend-val tabular", typeof h.aqi === "number" ? `AQI ${Math.round(h.aqi)}` : "--")
        );
        strip.appendChild(chip);
      }
      topSection.appendChild(strip);
    }
  }

  // Pollen section
  const divider = el("hr", "pollen-divider");
  const pollenSec = el("div", "pollen-section");
  const pollenHead = el("div", "pollen-head");
  const pTitle = el("h3", "card-title");
  pTitle.append(createUiIcon("leaf", 14), el("span", "", "花粉浓度"));
  pollenHead.append(
    pTitle,
    el("span", "card-subtitle", pollen.available ? "grains/m³" : "欧洲花粉季数据")
  );
  pollenSec.appendChild(pollenHead);

  if (pollen.available && Array.isArray(pollen.species) && pollen.species.length > 0) {
    const pGrid = el("div", "pollen-grid");
    for (const sp of pollen.species) {
      const item = el("div", "pollen-item");
      const rowTop = el("div", "pollen-item-top");
      rowTop.append(
        el("span", "pollen-name", sp.label || sp.key),
        el("span", "pollen-val tabular", `${fmtVal(sp.value)} · ${sp.level || ""}`)
      );
      const track = el("div", "pollen-bar-track");
      const fill = el("div", "pollen-bar-fill");
      if (sp.value >= 50) fill.classList.add("is-high");
      else if (sp.value >= 15) fill.classList.add("is-mid");
      fill.style.width = `${Math.max(sp.value > 0 ? 10 : 4, Math.min(100, (sp.value / 120) * 100))}%`;
      track.appendChild(fill);
      item.append(rowTop, track);
      pGrid.appendChild(item);
    }
    pollenSec.appendChild(pGrid);
  } else {
    pollenSec.appendChild(
      el("div", "pollen-empty", pollen.note || "花粉仅在欧洲花粉季提供；当前无花粉数据，无数据不等于浓度为零。")
    );
  }

  card.append(topSection, divider, pollenSec);
  return card;
}

function render() {
  if (state.loading && !state.snapshot) {
    rootEl.replaceChildren(buildSkeleton());
    return;
  }
  if (state.error && !state.snapshot) {
    rootEl.replaceChildren(buildErrorView());
    return;
  }

  const snap = state.snapshot;
  const frag = document.createDocumentFragment();
  frag.appendChild(buildTopbar(snap));

  if (state.error) {
    const errBanner = el("div", "notice-banner");
    errBanner.append(createUiIcon("alert", 15), el("span", "", `刷新失败：${state.error}`));
    frag.appendChild(errBanner);
  }

  if (Array.isArray(snap.bad_cities) && snap.bad_cities.length > 0) {
    const banner = el("div", "notice-banner");
    banner.append(
      createUiIcon("alert", 15),
      el("span", "", `以下配置城市格式有误已跳过：${snap.bad_cities.join("、")}`)
    );
    frag.appendChild(banner);
  }

  const grid = el("main", "bento-grid");
  grid.append(
    buildHeroCard(snap),
    buildHourlyCard(snap),
    buildDailyCard(snap),
    buildAirAndPollenCard(snap)
  );
  frag.appendChild(grid);

  if (snap.source_note) {
    frag.appendChild(el("footer", "studio-footer", snap.source_note));
  }

  rootEl.replaceChildren(frag);
}

async function loadInitialSnapshot(city = "") {
  state.loading = !state.snapshot;
  state.error = "";
  render();
  try {
    const snap = await querySnapshot(city);
    state.snapshot = snap;
    state.selectedCity = snap?.city?.name || city;
    state.activeHourIndex = 0;
    state.error = "";
  } catch (err) {
    state.error = err instanceof Error ? err.message : "加载失败";
  } finally {
    state.loading = false;
    render();
  }
}

function handleCitySwitchClick(city) {
  // Call actions.invoke synchronously inside the trusted click gesture before any await.
  const promise = invokeRefresh(city);
  state.refreshing = true;
  state.selectedCity = city;
  state.error = "";
  render();
  promise
    .then(({ toast, snapshot }) => {
      if (snapshot) {
        state.snapshot = snapshot;
        state.selectedCity = snapshot.city?.name || city;
        state.activeHourIndex = 0;
      }
      state.error = "";
      if (toast) showToast(toast);
    })
    .catch((err) => {
      state.error = err instanceof Error ? err.message : "切换城市失败";
      showToast(state.error);
    })
    .finally(() => {
      state.refreshing = false;
      render();
    });
}

function handleRefreshClick(city) {
  // Call actions.invoke synchronously inside the trusted click gesture before any await.
  const promise = invokeRefresh(city);
  state.refreshing = true;
  if (!state.snapshot) state.loading = true;
  state.error = "";
  render();
  promise
    .then(({ toast, snapshot }) => {
      if (snapshot) {
        state.snapshot = snapshot;
        state.selectedCity = snapshot.city?.name || city;
        state.activeHourIndex = 0;
      }
      state.error = "";
      showToast(toast || "已刷新天气数据");
    })
    .catch((err) => {
      state.error = err instanceof Error ? err.message : "刷新失败";
      showToast(state.error);
    })
    .finally(() => {
      state.loading = false;
      state.refreshing = false;
      render();
    });
}

function handleCopyClick(summaryText) {
  if (!summaryText) return;
  // Call clipboard.copy synchronously inside the trusted click gesture before any await.
  const promise = copySummaryText(summaryText);
  promise
    .then(() => {
      state.copied = true;
      render();
      showToast("已复制天气摘要");
      if (copyTimer) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        state.copied = false;
        render();
      }, 1800);
    })
    .catch(() => {
      showToast("复制失败，请重试");
    });
}

subscribeTheme((theme) => {
  state.theme = theme;
});

subscribeInvalidate(() => {
  void loadInitialSnapshot(state.selectedCity);
});

void loadInitialSnapshot("");
