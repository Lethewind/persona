// Interactive 24-hour SVG temperature & precipitation chart and 7-day normalized temperature range bar helpers.

import { svgEl } from "./icons.js";

let chartSeq = 0;

function formatNum(v) {
  if (v === undefined || v === null || Number.isNaN(v)) return "--";
  return Number.isInteger(v) ? String(v) : v.toFixed(1).replace(/\.0$/, "");
}

function buildSmoothPath(points) {
  if (!points.length) return "";
  if (points.length === 1) return `M ${points[0].x.toFixed(1)} ${points[0].y.toFixed(1)}`;
  let d = `M ${points[0].x.toFixed(1)} ${points[0].y.toFixed(1)}`;
  for (let i = 0; i < points.length - 1; i += 1) {
    const p0 = points[Math.max(0, i - 1)];
    const p1 = points[i];
    const p2 = points[i + 1];
    const p3 = points[Math.min(points.length - 1, i + 2)];
    const cp1x = p1.x + (p2.x - p0.x) / 6;
    const cp1y = p1.y + (p2.y - p0.y) / 6;
    const cp2x = p2.x - (p3.x - p1.x) / 6;
    const cp2y = p2.y - (p3.y - p1.y) / 6;
    d += ` C ${cp1x.toFixed(1)} ${cp1y.toFixed(1)}, ${cp2x.toFixed(1)} ${cp2y.toFixed(1)}, ${p2.x.toFixed(1)} ${p2.y.toFixed(1)}`;
  }
  return d;
}

export function renderHourlyChart({ hours, tempUnit, activeIndex, onSelect }) {
  const width = 640;
  const height = 224;
  const padLeft = 40;
  const padRight = 18;
  const padTop = 20;
  const padBottom = 34;
  const plotW = width - padLeft - padRight;
  const plotH = height - padTop - padBottom;
  const baselineY = padTop + plotH;

  if (!Array.isArray(hours) || hours.length === 0) {
    const empty = document.createElement("div");
    empty.className = "air-empty";
    empty.textContent = "暂无未来 24 小时逐时预报数据";
    return empty;
  }

  const clampedIndex = Math.max(0, Math.min(activeIndex, hours.length - 1));
  const temps = hours.map((h) => h.temperature);
  let minT = Math.min(...temps);
  let maxT = Math.max(...temps);
  if (maxT - minT < 2) {
    minT -= 1;
    maxT += 1;
  }
  const marginT = (maxT - minT) * 0.14;
  const domainMin = minT - marginT;
  const domainMax = maxT + marginT;
  const tempTop = padTop + 4;
  const tempBottom = baselineY - 28;
  const tempH = Math.max(40, tempBottom - tempTop);

  const stepX = hours.length > 1 ? plotW / (hours.length - 1) : 0;
  const points = hours.map((h, idx) => {
    const x = padLeft + idx * stepX;
    const ratio = (h.temperature - domainMin) / (domainMax - domainMin);
    const y = tempBottom - ratio * tempH;
    return { x, y, hour: h, idx };
  });

  chartSeq += 1;
  const areaGradId = `hourly-area-${chartSeq}`;
  const defs = svgEl("defs", {}, [
    svgEl("linearGradient", { id: areaGradId, x1: "0%", y1: "0%", x2: "0%", y2: "100%" }, [
      svgEl("stop", { offset: "0%", "stop-color": "var(--accent)", "stop-opacity": 0.26 }),
      svgEl("stop", { offset: "85%", "stop-color": "var(--accent)", "stop-opacity": 0.03 }),
      svgEl("stop", { offset: "100%", "stop-color": "var(--accent)", "stop-opacity": 0 }),
    ]),
  ]);

  const gridNodes = [];
  const tickValues = [maxT, (maxT + minT) / 2, minT];
  for (const val of tickValues) {
    const ratio = (val - domainMin) / (domainMax - domainMin);
    const y = tempBottom - ratio * tempH;
    gridNodes.push(
      svgEl("line", {
        x1: padLeft,
        y1: y.toFixed(1),
        x2: width - padRight,
        y2: y.toFixed(1),
        class: "chart-grid-line",
      })
    );
    const label = svgEl("text", {
      x: padLeft - 8,
      y: (y + 3.5).toFixed(1),
      "text-anchor": "end",
      class: "chart-axis-text",
    });
    label.textContent = `${formatNum(val)}°`;
    gridNodes.push(label);
  }

  // Subtle precipitation bars anchored to the bottom of the plot area.
  const barWidth = Math.max(6, Math.min(14, stepX * 0.46));
  const maxBarH = 44;
  const precipBars = [];
  for (const pt of points) {
    const p = typeof pt.hour.precip_probability === "number" ? pt.hour.precip_probability : 0;
    if (p <= 0) continue;
    const h = Math.max(3, (Math.min(100, p) / 100) * maxBarH);
    const rect = svgEl("rect", {
      x: (pt.x - barWidth / 2).toFixed(1),
      y: (baselineY - h).toFixed(1),
      width: barWidth.toFixed(1),
      height: h.toFixed(1),
      rx: 3,
      class: pt.idx === clampedIndex ? "chart-precip-bar is-active" : "chart-precip-bar",
      "data-bar-idx": pt.idx,
    });
    precipBars.push(rect);
  }

  const linePath = buildSmoothPath(points);
  const firstPt = points[0];
  const lastPt = points[points.length - 1];
  const areaPath = `${linePath} L ${lastPt.x.toFixed(1)} ${baselineY.toFixed(1)} L ${firstPt.x.toFixed(1)} ${baselineY.toFixed(1)} Z`;

  // X-axis time ticks (every 3 hours, avoiding crowding near the right edge).
  const xTickNodes = [];
  const stride = hours.length > 16 ? 3 : 2;
  for (let i = 0; i < points.length; i += 1) {
    const isLast = i === points.length - 1;
    if (i % stride !== 0 && !isLast) continue;
    if (!isLast && points.length - 1 - i < 3) continue;
    const pt = points[i];
    const t = svgEl("text", {
      x: pt.x.toFixed(1),
      y: (height - 10).toFixed(1),
      "text-anchor": i === 0 ? "start" : isLast ? "end" : "middle",
      class: "chart-axis-text",
    });
    t.textContent = pt.hour.short_label || pt.hour.label;
    xTickNodes.push(t);
  }

  const activePt = points[clampedIndex];
  const cursorLine = svgEl("line", {
    x1: activePt.x.toFixed(1),
    y1: padTop,
    x2: activePt.x.toFixed(1),
    y2: baselineY,
    class: "chart-cursor-line",
  });
  const activeHalo = svgEl("circle", {
    cx: activePt.x.toFixed(1),
    cy: activePt.y.toFixed(1),
    r: 9,
    class: "chart-active-halo",
  });
  const activeDot = svgEl("circle", {
    cx: activePt.x.toFixed(1),
    cy: activePt.y.toFixed(1),
    r: 4.5,
    class: "chart-active-dot",
  });

  // Hit columns for crisp hover & click interaction without getBoundingClientRect.
  const hitNodes = [];
  const colW = hours.length > 1 ? stepX : plotW;
  for (const pt of points) {
    const rx = Math.max(padLeft - 6, pt.x - colW / 2);
    const hit = svgEl("rect", {
      x: rx.toFixed(1),
      y: padTop,
      width: colW.toFixed(1),
      height: (plotH + 10).toFixed(1),
      class: "chart-hit",
      "data-hour-idx": pt.idx,
    });
    hit.addEventListener("pointerenter", () => onSelect(pt.idx));
    hit.addEventListener("click", () => onSelect(pt.idx));
    hitNodes.push(hit);
  }

  const svg = svgEl(
    "svg",
    {
      viewBox: `0 0 ${width} ${height}`,
      class: "hourly-svg",
      role: "img",
      tabindex: "0",
      "aria-label": `未来 24 小时气温（${tempUnit}）与降水概率曲线，支持悬停、点击或左右方向键查看逐时读数`,
    },
    [
      defs,
      svgEl("g", {}, gridNodes),
      svgEl("g", {}, precipBars),
      svgEl("path", { d: areaPath, fill: `url(#${areaGradId})` }),
      svgEl("path", { d: linePath, class: "chart-temp-line" }),
      cursorLine,
      activeHalo,
      activeDot,
      svgEl("g", {}, xTickNodes),
      svgEl("g", {}, hitNodes),
    ]
  );

  svg.addEventListener("keydown", (event) => {
    if (event.key === "ArrowLeft") {
      event.preventDefault();
      onSelect(Math.max(0, clampedIndex - 1));
    } else if (event.key === "ArrowRight") {
      event.preventDefault();
      onSelect(Math.min(hours.length - 1, clampedIndex + 1));
    }
  });

  return svg;
}

export function computeWeekTempBounds(daily) {
  let min = Infinity;
  let max = -Infinity;
  for (const d of daily || []) {
    if (typeof d.low === "number") min = Math.min(min, d.low);
    if (typeof d.high === "number") max = Math.max(max, d.high);
  }
  if (!Number.isFinite(min) || !Number.isFinite(max)) {
    return { min: 0, max: 1, span: 1 };
  }
  const span = Math.max(1, max - min);
  return { min, max, span };
}

export function buildTempRangeBar(day, bounds, currentTemp, isToday) {
  const track = document.createElement("div");
  track.className = "temp-bar-track";
  if (typeof day.low === "number" && typeof day.high === "number") {
    const leftPct = Math.max(0, Math.min(100, ((day.low - bounds.min) / bounds.span) * 100));
    const rightPct = Math.max(leftPct, Math.min(100, ((day.high - bounds.min) / bounds.span) * 100));
    const widthPct = Math.max(6, rightPct - leftPct);
    const fill = document.createElement("div");
    fill.className = "temp-bar-fill";
    fill.style.left = `${leftPct.toFixed(1)}%`;
    fill.style.width = `${Math.min(100 - leftPct, widthPct).toFixed(1)}%`;
    track.appendChild(fill);

    if (isToday && typeof currentTemp === "number") {
      const nowPct = Math.max(leftPct, Math.min(rightPct, ((currentTemp - bounds.min) / bounds.span) * 100));
      const dot = document.createElement("div");
      dot.className = "temp-bar-now";
      dot.style.left = `${nowPct.toFixed(1)}%`;
      dot.title = `当前 ${formatNum(currentTemp)}°`;
      track.appendChild(dot);
    }
  }
  return track;
}
