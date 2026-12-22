// Pure DOM SVG micro-icons (zero external assets, zero URI strings).

const SVG_NS = document.getElementById("svg-ns-probe").namespaceURI;

function svgEl(tag, attrs = {}, children = []) {
  const node = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v !== undefined && v !== null) node.setAttribute(k, String(v));
  }
  for (const child of children) {
    if (child) node.appendChild(child);
  }
  return node;
}

const ICONS = {
  lock: [
    ["rect", { x: 4, y: 11, width: 16, height: 10, rx: 2.5 }],
    ["path", { d: "M8 11V7a4 4 0 0 1 8 0v4" }],
  ],
  unlock: [
    ["rect", { x: 4, y: 11, width: 16, height: 10, rx: 2.5 }],
    ["path", { d: "M8 11V7a4 4 0 0 1 7.6-1.7" }],
  ],
  shield: [
    ["path", { d: "M12 3l7 3v5c0 4.6-3 8.5-7 10-4-1.5-7-5.4-7-10V6l7-3z" }],
  ],
  shieldCheck: [
    ["path", { d: "M12 3l7 3v5c0 4.6-3 8.5-7 10-4-1.5-7-5.4-7-10V6l7-3z" }],
    ["path", { d: "M9 12l2 2 4-4" }],
  ],
  copy: [
    ["rect", { x: 9, y: 9, width: 11, height: 11, rx: 2 }],
    ["path", { d: "M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" }],
  ],
  check: [
    ["path", { d: "M5 12.5l4.5 4.5L19 7.5" }],
  ],
  eye: [
    ["path", { d: "M2.5 12s3.5-6.5 9.5-6.5S21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12z" }],
    ["circle", { cx: 12, cy: 12, r: 2.8 }],
  ],
  eyeOff: [
    ["path", { d: "M3 3l18 18" }],
    ["path", { d: "M10.6 5.7A9.6 9.6 0 0 1 12 5.5c6 0 9.5 6.5 9.5 6.5a17 17 0 0 1-3.1 4" }],
    ["path", { d: "M6.5 7.4A16.5 16.5 0 0 0 2.5 12s3.5 6.5 9.5 6.5c1.5 0 2.9-.3 4.1-.9" }],
  ],
  search: [
    ["circle", { cx: 11, cy: 11, r: 6.5 }],
    ["path", { d: "M20 20l-4.2-4.2" }],
  ],
  x: [
    ["path", { d: "M6 6l12 12" }],
    ["path", { d: "M18 6L6 18" }],
  ],
  plus: [
    ["path", { d: "M12 5v14" }],
    ["path", { d: "M5 12h14" }],
  ],
  edit: [
    ["path", { d: "M12 20h9" }],
    ["path", { d: "M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4L16.5 3.5z" }],
  ],
  trash: [
    ["path", { d: "M4 7h16" }],
    ["path", { d: "M10 11v6" }],
    ["path", { d: "M14 11v6" }],
    ["path", { d: "M6 7l1 12a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-12" }],
    ["path", { d: "M9 7V4a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v3" }],
  ],
  pin: [
    ["path", { d: "M12 17v5" }],
    ["path", { d: "M8 4h8l-1.5 5 2.5 3H7l2.5-3L8 4z" }],
  ],
  chevronLeft: [
    ["path", { d: "M15 6l-6 6 6 6" }],
  ],
  chevronRight: [
    ["path", { d: "M9 6l6 6-6 6" }],
  ],
  chevronDown: [
    ["path", { d: "M6 9l6 6 6-6" }],
  ],
  arrowLeft: [
    ["path", { d: "M19 12H5" }],
    ["path", { d: "M11 6l-6 6 6 6" }],
  ],
  arrowUp: [
    ["path", { d: "M12 19V5" }],
    ["path", { d: "M6 11l6-6 6 6" }],
  ],
  arrowDown: [
    ["path", { d: "M12 5v14" }],
    ["path", { d: "M6 13l6 6 6-6" }],
  ],
  car: [
    ["path", { d: "M5 11l1.8-4.5A2 2 0 0 1 8.7 5.2h6.6a2 2 0 0 1 1.9 1.3L19 11" }],
    ["rect", { x: 3, y: 11, width: 18, height: 6, rx: 2 }],
    ["circle", { cx: 7, cy: 17, r: 1.7, fill: "var(--surface)" }],
    ["circle", { cx: 17, cy: 17, r: 1.7, fill: "var(--surface)" }],
  ],
  home: [
    ["path", { d: "M3 10.5L12 3.5l9 7" }],
    ["path", { d: "M5.5 9.5V19.5a1.5 1.5 0 0 0 1.5 1.5h10a1.5 1.5 0 0 0 1.5-1.5V9.5" }],
    ["path", { d: "M10 21v-6h4v6" }],
  ],
  book: [
    ["path", { d: "M4 5.5A2.5 2.5 0 0 1 6.5 3H12v17H6.5A2.5 2.5 0 0 0 4 21V5.5z" }],
    ["path", { d: "M20 5.5A2.5 2.5 0 0 0 17.5 3H12v17h5.5a2.5 2.5 0 0 1 2.5 1V5.5z" }],
  ],
  star: [
    ["path", { d: "M12 3.2l2.7 5.5 6.1.9-4.4 4.3 1 6.1L12 17.1 6.6 20l1-6.1-4.4-4.3 6.1-.9L12 3.2z" }],
  ],
  bag: [
    ["rect", { x: 3.5, y: 7.5, width: 17, height: 12.5, rx: 2.5 }],
    ["path", { d: "M8.5 7.5V6a3.5 3.5 0 0 1 7 0v1.5" }],
    ["path", { d: "M3.5 12.5h17" }],
  ],
  tag: [
    ["path", { d: "M12.2 3.5H5.5a2 2 0 0 0-2 2v6.7a2 2 0 0 0 .6 1.4l7.4 7.4a2 2 0 0 0 2.8 0l6.2-6.2a2 2 0 0 0 0-2.8L13.6 4.1a2 2 0 0 0-1.4-.6z" }],
    ["circle", { cx: 8, cy: 8, r: 1.2, fill: "currentColor" }],
  ],
  cpu: [
    ["rect", { x: 6.5, y: 6.5, width: 11, height: 11, rx: 2 }],
    ["rect", { x: 10, y: 10, width: 4, height: 4, rx: 0.6 }],
    ["path", { d: "M9.5 3.5v3M14.5 3.5v3M9.5 17.5v3M14.5 17.5v3M3.5 9.5h3M3.5 14.5h3M17.5 9.5h3M17.5 14.5h3" }],
  ],
  card: [
    ["rect", { x: 2.5, y: 4.5, width: 19, height: 15, rx: 2.5 }],
    ["path", { d: "M6.5 9.5h5" }],
    ["path", { d: "M6.5 13.5h8" }],
    ["path", { d: "M6.5 16h3.5" }],
  ],
  user: [
    ["circle", { cx: 12, cy: 8, r: 3.5 }],
    ["path", { d: "M5 20a7 7 0 0 1 14 0" }],
  ],
  users: [
    ["circle", { cx: 9, cy: 8.5, r: 3 }],
    ["path", { d: "M3.5 19.5a5.5 5.5 0 0 1 11 0" }],
    ["circle", { cx: 16.5, cy: 9.5, r: 2.3 }],
    ["path", { d: "M16 14.2a4.5 4.5 0 0 1 4.5 5.3" }],
  ],
  building: [
    ["rect", { x: 4, y: 3, width: 16, height: 18, rx: 2 }],
    ["path", { d: "M9 8h1M14 8h1M9 12h1M14 12h1M9 16h6" }],
  ],
  phone: [
    ["path", { d: "M6.5 3.5h3l1.5 4-2 1.5a11 11 0 0 0 6 6l1.5-2 4 1.5v3a2 2 0 0 1-2.2 2A16 16 0 0 1 4.5 5.7 2 2 0 0 1 6.5 3.5z" }],
  ],
  mail: [
    ["rect", { x: 3, y: 5, width: 18, height: 14, rx: 2 }],
    ["path", { d: "M4 7l8 6 8-6" }],
  ],
  mapPin: [
    ["path", { d: "M12 21s6.5-5.6 6.5-11a6.5 6.5 0 1 0-13 0c0 5.4 6.5 11 6.5 11z" }],
    ["circle", { cx: 12, cy: 10, r: 2.3 }],
  ],
  receipt: [
    ["path", { d: "M5 3h14v18l-2.5-1.6L14 21l-2-1.6L10 21l-2.5-1.6L5 21V3z" }],
    ["path", { d: "M8.5 8h7M8.5 12h7M8.5 16h4.5" }],
  ],
  creditCard: [
    ["rect", { x: 2.5, y: 5, width: 19, height: 14, rx: 2.5 }],
    ["path", { d: "M2.5 10h19" }],
    ["path", { d: "M6.5 15h4" }],
  ],
  idCard: [
    ["rect", { x: 2.5, y: 4.5, width: 19, height: 15, rx: 2.5 }],
    ["circle", { cx: 8.5, cy: 10.5, r: 1.8 }],
    ["path", { d: "M5.8 15.5a3 3 0 0 1 5.4 0" }],
    ["path", { d: "M14 10h4.5M14 13.5h3.5" }],
  ],
  bolt: [
    ["path", { d: "M13 2.5L4.5 13h6.5l-1 8.5L19.5 11H13l0-8.5z" }],
  ],
  heart: [
    ["path", { d: "M12 20s-7.5-4.7-7.5-10.2A4.3 4.3 0 0 1 12 7a4.3 4.3 0 0 1 7.5 2.8C19.5 15.3 12 20 12 20z" }],
  ],
  folder: [
    ["path", { d: "M3 7a2 2 0 0 1 2-2h4.2l2 2H19a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z" }],
  ],
  sliders: [
    ["path", { d: "M4 7h16M4 17h16" }],
    ["circle", { cx: 9, cy: 7, r: 2, fill: "var(--surface)" }],
    ["circle", { cx: 15, cy: 17, r: 2, fill: "var(--surface)" }],
  ],
  alert: [
    ["path", { d: "M12 3.5L21 19.5H3L12 3.5z" }],
    ["path", { d: "M12 9.5v4.5" }],
    ["circle", { cx: 12, cy: 16.7, r: 0.7, fill: "currentColor" }],
  ],
  clock: [
    ["circle", { cx: 12, cy: 12, r: 8.5 }],
    ["path", { d: "M12 7.5V12l3 2" }],
  ],
  key: [
    ["circle", { cx: 8, cy: 14, r: 4 }],
    ["path", { d: "M11 11l8.5-8.5M16 6l2.5 2.5M18.5 3.5L21 6" }],
  ],
  refresh: [
    ["path", { d: "M20 12a8 8 0 1 1-2.3-5.6" }],
    ["path", { d: "M20 4.5V10h-5.5" }],
  ],
  listChecks: [
    ["path", { d: "M4 7.5l1.6 1.6L8.5 6" }],
    ["path", { d: "M11.5 7.5H20" }],
    ["path", { d: "M4 13l1.6 1.6L8.5 11.5" }],
    ["path", { d: "M11.5 13H20" }],
    ["path", { d: "M4 18.5l1.6 1.6L8.5 17" }],
    ["path", { d: "M11.5 18.5H20" }],
  ],
};

export function createIcon(name, size = 16, extraClass = "") {
  const shapes = ICONS[name] || ICONS.folder;
  const children = shapes.map(([tag, attrs]) => svgEl(tag, attrs));
  const svg = svgEl(
    "svg",
    {
      width: size,
      height: size,
      viewBox: "0 0 24 24",
      fill: "none",
      stroke: "currentColor",
      "stroke-width": "1.75",
      "stroke-linecap": "round",
      "stroke-linejoin": "round",
      "aria-hidden": "true",
    },
    children
  );
  if (extraClass) svg.setAttribute("class", extraClass);
  return svg;
}

export const CUSTOM_TYPE_ICONS = [
  "folder",
  "car",
  "shield",
  "home",
  "book",
  "card",
  "star",
  "heart",
  "bag",
  "tag",
  "bolt",
  "cpu",
];

const TEMPLATE_ICONS = {
  identity: "user",
  contact: "phone",
  address: "mapPin",
  invoice: "receipt",
  bank_card: "creditCard",
  document: "idCard",
  vehicle: "car",
  insurance: "shield",
  membership: "star",
  utility_account: "bolt",
  emergency_health: "heart",
  key_contact: "users",
  custom: "folder",
};

export function templateIconName(templateId, source = null) {
  if (typeof source === "string" && ICONS[source]) {
    return source;
  }
  if (source && typeof source === "object") {
    const list = Array.isArray(source)
      ? source
      : Array.isArray(source.templates)
        ? source.templates
        : Array.isArray(source.custom_types)
          ? source.custom_types
          : null;
    if (list) {
      const found = list.find((item) => item && item.id === templateId);
      if (found && found.icon && ICONS[found.icon]) {
        return found.icon;
      }
    }
  }
  return TEMPLATE_ICONS[templateId] || "folder";
}
