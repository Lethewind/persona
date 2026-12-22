// Handcrafted SVG weather illustrations and crisp UI micro-icons built purely via DOM APIs.

const SVG_NS = document.getElementById("svg-ns-probe").namespaceURI;
let gradSeq = 0;

export function svgEl(tag, attrs = {}, children = []) {
  const node = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v !== undefined && v !== null) node.setAttribute(k, String(v));
  }
  for (const child of children) {
    if (child) node.appendChild(child);
  }
  return node;
}

function nextId(prefix) {
  gradSeq += 1;
  return `${prefix}-${gradSeq}`;
}

export function weatherMood(code) {
  if (code === 0 || code === 1) return "clear";
  if (code === 2 || code === 3) return "cloudy";
  if (code === 45 || code === 48) return "fog";
  if ((code >= 51 && code <= 67) || (code >= 80 && code <= 82)) return "rain";
  if ((code >= 71 && code <= 77) || code === 85 || code === 86) return "snow";
  if (code >= 95 && code <= 99) return "storm";
  return "cloudy";
}

function makeLinearGradient(id, x1, y1, x2, y2, stops) {
  return svgEl(
    "linearGradient",
    { id, x1, y1, x2, y2 },
    stops.map(([offset, color, opacity]) =>
      svgEl("stop", {
        offset,
        "stop-color": color,
        ...(opacity !== undefined ? { "stop-opacity": opacity } : {}),
      })
    )
  );
}

function makeSun(cx, cy, r, sunGradId, withRays) {
  const children = [];
  if (withRays) {
    children.push(
      svgEl("circle", { cx, cy, r: r * 1.48, fill: "#ffb340", opacity: 0.18 })
    );
    const rays = [];
    for (let i = 0; i < 8; i += 1) {
      const angle = (i * Math.PI) / 4;
      const x1 = cx + Math.cos(angle) * (r * 1.24);
      const y1 = cy + Math.sin(angle) * (r * 1.24);
      const x2 = cx + Math.cos(angle) * (r * 1.52);
      const y2 = cy + Math.sin(angle) * (r * 1.52);
      rays.push(
        svgEl("line", {
          x1: x1.toFixed(1),
          y1: y1.toFixed(1),
          x2: x2.toFixed(1),
          y2: y2.toFixed(1),
          stroke: "#ffaa2b",
          "stroke-width": 2.4,
          "stroke-linecap": "round",
          opacity: 0.78,
        })
      );
    }
    children.push(svgEl("g", {}, rays));
  }
  children.push(svgEl("circle", { cx, cy, r, fill: `url(#${sunGradId})` }));
  return svgEl("g", {}, children);
}

function makeMoon(cx, cy, r, moonGradId) {
  const path = `M ${cx + r * 0.15} ${cy - r} A ${r} ${r} 0 1 0 ${cx + r} ${cy + r * 0.25} A ${r * 0.78} ${r * 0.78} 0 1 1 ${cx + r * 0.15} ${cy - r} Z`;
  return svgEl("g", {}, [
    svgEl("circle", { cx: cx - 2, cy, r: r * 1.35, fill: "#8aa8ff", opacity: 0.14 }),
    svgEl("path", { d: path, fill: `url(#${moonGradId})` }),
    svgEl("circle", { cx: cx + r * 0.85, cy: cy - r * 0.55, r: 1.6, fill: "#d7e3ff", opacity: 0.85 }),
    svgEl("circle", { cx: cx + r * 1.15, cy: cy - r * 0.1, r: 1.1, fill: "#d7e3ff", opacity: 0.6 }),
  ]);
}

function makeCloud(tx, ty, scale, gradId, opacity = 1) {
  const d = "M 18 36 H 52 C 58.6 36 64 30.8 64 24.4 C 64 18.4 59.3 13.5 53.3 13 C 51.3 6.6 45.3 2 38.2 2 C 29.5 2 22.4 8.8 22.1 17.4 C 15.8 18 11 23.2 11 29.6 C 11 33.2 14.1 36 18 36 Z";
  return svgEl("g", { transform: `translate(${tx} ${ty}) scale(${scale})`, opacity }, [
    svgEl("path", { d, fill: `url(#${gradId})` }),
  ]);
}

export function createWeatherIllustration(code, isDay = true, size = 84) {
  const mood = weatherMood(code);
  const sunId = nextId("sun");
  const moonId = nextId("moon");
  const cloudId = nextId("cloud");
  const cloudBackId = nextId("cloudb");
  const rainId = nextId("rain");

  const defs = svgEl("defs", {}, [
    makeLinearGradient(sunId, "0%", "0%", "100%", "100%", [
      ["0%", "#ffe169"],
      ["55%", "#ffb32c"],
      ["100%", "#f5851f"],
    ]),
    makeLinearGradient(moonId, "0%", "0%", "100%", "100%", [
      ["0%", "#eef3ff"],
      ["100%", "#9ab4f8"],
    ]),
    makeLinearGradient(cloudId, "0%", "0%", "0%", "100%", [
      ["0%", "#ffffff"],
      ["100%", "#cfd8e6"],
    ]),
    makeLinearGradient(cloudBackId, "0%", "0%", "0%", "100%", [
      ["0%", "#dce4f0"],
      ["100%", "#aab7cb"],
    ]),
    makeLinearGradient(rainId, "0%", "0%", "0%", "100%", [
      ["0%", "#66b8ff"],
      ["100%", "#1e78f0"],
    ]),
  ]);

  const layers = [defs];

  if (mood === "clear") {
    if (isDay) {
      layers.push(makeSun(42, 42, 18, sunId, true));
    } else {
      layers.push(makeMoon(40, 42, 18, moonId));
    }
  } else if (mood === "cloudy") {
    if (code === 2) {
      layers.push(isDay ? makeSun(52, 27, 13.5, sunId, true) : makeMoon(52, 26, 12.5, moonId));
      layers.push(makeCloud(4, 29, 0.98, cloudId));
    } else {
      layers.push(makeCloud(16, 16, 0.82, cloudBackId, 0.88));
      layers.push(makeCloud(2, 29, 1.02, cloudId));
    }
  } else if (mood === "fog") {
    layers.push(makeCloud(6, 14, 0.92, cloudId, 0.92));
    for (const [y, x1, x2, op] of [
      [56, 14, 68, 0.72],
      [63, 20, 62, 0.56],
      [70, 16, 54, 0.42],
    ]) {
      layers.push(
        svgEl("line", {
          x1,
          y1: y,
          x2,
          y2: y,
          stroke: "#9fb0c7",
          "stroke-width": 3.4,
          "stroke-linecap": "round",
          opacity: op,
        })
      );
    }
  } else if (mood === "rain") {
    if (code === 51 || code === 61 || code === 80) {
      layers.push(isDay ? makeSun(54, 22, 11.5, sunId, false) : makeMoon(54, 22, 11, moonId));
    }
    layers.push(makeCloud(5, 16, 0.98, cloudId));
    const drops = [
      [25, 56, 21, 68],
      [39, 58, 35, 72],
      [53, 56, 49, 68],
    ];
    for (const [x1, y1, x2, y2] of drops) {
      layers.push(
        svgEl("line", {
          x1,
          y1,
          x2,
          y2,
          stroke: `url(#${rainId})`,
          "stroke-width": 3.2,
          "stroke-linecap": "round",
        })
      );
    }
  } else if (mood === "snow") {
    layers.push(makeCloud(5, 15, 0.98, cloudId));
    for (const [cx, cy, r] of [
      [25, 60, 2.8],
      [41, 66, 3.1],
      [55, 59, 2.7],
      [33, 72, 2.2],
      [50, 71, 2.2],
    ]) {
      layers.push(svgEl("circle", { cx, cy, r, fill: "#7cc4ff" }));
    }
  } else if (mood === "storm") {
    layers.push(makeCloud(14, 12, 0.82, cloudBackId, 0.92));
    layers.push(makeCloud(4, 18, 0.98, cloudId));
    layers.push(
      svgEl("polygon", {
        points: "43,49 33,64 41,64 37,77 52,59 44,59 48,49",
        fill: "#ffb829",
      })
    );
    layers.push(
      svgEl("line", {
        x1: 23,
        y1: 58,
        x2: 19,
        y2: 69,
        stroke: `url(#${rainId})`,
        "stroke-width": 2.8,
        "stroke-linecap": "round",
      })
    );
  }

  return svgEl(
    "svg",
    {
      viewBox: "0 0 84 84",
      width: size,
      height: size,
      "aria-hidden": "true",
    },
    layers
  );
}

export function createMiniWeatherIcon(code, size = 20) {
  return createWeatherIllustration(code, true, size);
}

export function createUiIcon(name, size = 15) {
  const base = {
    viewBox: "0 0 20 20",
    width: size,
    height: size,
    fill: "none",
    stroke: "currentColor",
    "stroke-width": 1.7,
    "stroke-linecap": "round",
    "stroke-linejoin": "round",
    "aria-hidden": "true",
  };

  switch (name) {
    case "refresh":
      return svgEl("svg", base, [
        svgEl("path", { d: "M16.5 10a6.5 6.5 0 1 1-1.6-4.3" }),
        svgEl("path", { d: "M16.5 3.8v3.6h-3.6" }),
      ]);
    case "copy":
      return svgEl("svg", base, [
        svgEl("rect", { x: 7, y: 7, width: 9.5, height: 9.5, rx: 2 }),
        svgEl("path", { d: "M4.5 13H4a1.5 1.5 0 0 1-1.5-1.5V4A1.5 1.5 0 0 1 4 2.5h7.5A1.5 1.5 0 0 1 13 4v.5" }),
      ]);
    case "check":
      return svgEl("svg", base, [
        svgEl("path", { d: "M4.5 10.5l3.6 3.6 7.4-7.8" }),
      ]);
    case "thermo":
      return svgEl("svg", base, [
        svgEl("path", { d: "M10 3a2 2 0 0 0-2 2v6.3a3.5 3.5 0 1 0 4 0V5a2 2 0 0 0-2-2z" }),
      ]);
    case "droplet":
      return svgEl("svg", base, [
        svgEl("path", { d: "M10 2.8S5 8.5 5 12a5 5 0 0 0 10 0c0-3.5-5-9.2-5-9.2z" }),
      ]);
    case "wind":
      return svgEl("svg", base, [
        svgEl("path", { d: "M3 7.5h9.5a2 2 0 1 0-1.8-2.8" }),
        svgEl("path", { d: "M3 11h12a2 2 0 1 1-1.7 3" }),
        svgEl("path", { d: "M3 14.5h5.5" }),
      ]);
    case "sun":
      return svgEl("svg", base, [
        svgEl("circle", { cx: 10, cy: 10, r: 3.3 }),
        svgEl("path", { d: "M10 2.5v1.8M10 15.7v1.8M2.5 10h1.8M15.7 10h1.8M4.7 4.7l1.3 1.3M14 14l1.3 1.3M15.3 4.7L14 6M6 14l-1.3 1.3" }),
      ]);
    case "gauge":
      return svgEl("svg", base, [
        svgEl("path", { d: "M4 14.5a6.5 6.5 0 1 1 12 0" }),
        svgEl("path", { d: "M10 11.5l3-3.2" }),
        svgEl("circle", { cx: 10, cy: 12, r: 1.2, fill: "currentColor" }),
      ]);
    case "sunrise":
      return svgEl("svg", base, [
        svgEl("path", { d: "M3 15h14" }),
        svgEl("path", { d: "M6 15a4 4 0 0 1 8 0" }),
        svgEl("path", { d: "M10 4v4M8 6l2-2 2 2" }),
      ]);
    case "clock":
      return svgEl("svg", base, [
        svgEl("circle", { cx: 10, cy: 10, r: 7 }),
        svgEl("path", { d: "M10 6.2V10l2.8 1.6" }),
      ]);
    case "calendar":
      return svgEl("svg", base, [
        svgEl("rect", { x: 3, y: 4.5, width: 14, height: 12.5, rx: 2 }),
        svgEl("path", { d: "M3 8.5h14M6.8 2.8v3M13.2 2.8v3" }),
      ]);
    case "leaf":
      return svgEl("svg", base, [
        svgEl("path", { d: "M15.8 4.2C9.5 4.4 5 7.7 4.5 14.8c7.1-.5 10.4-5 11.3-10.6z" }),
        svgEl("path", { d: "M4.5 15.5l5.5-5.5" }),
      ]);
    case "alert":
      return svgEl("svg", base, [
        svgEl("circle", { cx: 10, cy: 10, r: 7.2 }),
        svgEl("path", { d: "M10 6.5v4.2" }),
        svgEl("circle", { cx: 10, cy: 13.6, r: 0.7, fill: "currentColor" }),
      ]);
    case "arrow-up":
      return svgEl("svg", base, [
        svgEl("path", { d: "M10 15.5V4.8M6.2 8.4L10 4.5l3.8 3.9" }),
      ]);
    default:
      return svgEl("svg", base, [svgEl("circle", { cx: 10, cy: 10, r: 6 })]);
  }
}
