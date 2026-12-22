/* Mahjong Soul 2.5D Interactive Table & WWYD Analyzer (offline QuickJS-safe) */
(function () {
 "use strict";
 const Solver = globalThis.MahjongSolver;
 const I18N = {
  zh: {
   tabTrainer: "牌效练习", tabWWYD: "何切分析", nextHand: "下一手", random14: "随机14张",
   roundPrefix: ["東一局", "東二局", "東三局", "東四局", "南一局", "南二局", "南三局", "南四局"],
   seatWinds: ["東", "南", "西", "北"],
   seatNames: { self: "自家", right: "下家", top: "对家", left: "上家" },
   doraActual: "宝",
   subTrainer: (r) => "牌效练习 · 四人半庄" + (r ? " · 赤五开启" : ""),
   subWWYD: (r) => "何切分析 · 离线求解" + (r ? " · 赤五" : ""),
   feltNavyShort: "蓝", feltJadeShort: "绿", redShort: "赤",
   shantenWin: "和了", shantenTenpai: "听牌", shantenN: (n) => n + "向听",
   verdictOptimal: "★ 最优切牌",
   verdictBacktrack: (d) => "退向听 (+" + d + "向听)",
   verdictSuboptimal: (d) => "可优化 (少 " + d + " 枚进张)",
   cutPrefix: "切 ", ukeireSummary: (c, k) => c + " 枚 · " + k + " 种",
   noImproving: "无有效进张", crownOptimal: "最优", markCut: "已切",
   rankOptimal: "★ 最优", rankPicked: "你的切牌", retryHand: "重做", openInWWYD: "转入何切",
   backtrackToggle: (n, o) => (o ? "收起" : "展开") + "退向听候选 (" + n + " 种)",
   pickerTitle: "37牌立体选牌盘",
   pickerTip: "点击上方立体牌加入手牌（满14张替换摸牌），点击底部手牌或可见牌直接移除",
   targetHand: (n) => "手牌 " + n + "/14", targetVisible: (n) => "可见牌 " + n,
   undo: "撤销", clear: "清空", suitNames: ["万", "筒", "索", "字"],
   mpszHandPh: "手牌 MPSZ (如 456m24p45s1122233z)", mpszVisPh: "可见牌 (如 3p5m)", mpszApply: "同步",
   resultTitle14: "何切排行与有效进张", resultTitle13: "13张有效进张分析",
   visibleLabel: "可见牌:", visibleNone: "无（切至「可见牌」可点选加入）",
   waitingPrompt: (h) => "已选 " + h + " 张手牌，继续点选至 13 或 14 张即可实时计算。",
   handEmptyHint: "点击上方 37 牌盘组建手牌", kindsUnit: "种", tilesUnit: "枚",
   settingsTitle: "牌桌设置与快捷键", feltLabel: "台呢配色", feltNavy: "深海藏青蓝", feltJade: "经典深玉绿",
   red5Label: "赤宝牌（赤五）", on: "开启", off: "关闭", langLabel: "界面语言", statsLabel: "本轮战绩",
   statsSummary: (h, tot, s) => tot > 0 ? Math.round((h / tot) * 100) + "% (" + h + "/" + tot + ") · 连对 " + s : "暂无记录",
   kbdSelect: "选牌", kbdDiscard: "切出", kbdNext: "下一手", kbdEsc: "收起浮层",
  },
  en: {
   tabTrainer: "Trainer", tabWWYD: "WWYD", nextHand: "Next Hand", random14: "Random 14",
   roundPrefix: ["East 1", "East 2", "East 3", "East 4", "South 1", "South 2", "South 3", "South 4"],
   seatWinds: ["E", "S", "W", "N"],
   seatNames: { self: "You", right: "Right", top: "Across", left: "Left" },
   doraActual: "Dora",
   subTrainer: (r) => "Efficiency Drill · 4P South" + (r ? " · Red 5" : ""),
   subWWYD: (r) => "WWYD Analyzer · Offline" + (r ? " · Red 5" : ""),
   feltNavyShort: "B", feltJadeShort: "G", redShort: "R5",
   shantenWin: "AGARI", shantenTenpai: "TENPAI", shantenN: (n) => n + "-Shanten",
   verdictOptimal: "★ Optimal Cut",
   verdictBacktrack: (d) => "Backtracks (+" + d + " shanten)",
   verdictSuboptimal: (d) => "Suboptimal (-" + d + " tiles)",
   cutPrefix: "Cut ", ukeireSummary: (c, k) => c + " tiles · " + k + " kinds",
   noImproving: "No improving draws", crownOptimal: "BEST", markCut: "CUT",
   rankOptimal: "★ Best", rankPicked: "Yours", retryHand: "Retry", openInWWYD: "WWYD",
   backtrackToggle: (n, o) => (o ? "Hide " : "Show ") + "Backtracking (" + n + ")",
   pickerTitle: "37-Tile Visual Picker",
   pickerTip: "Click any 3D tile to add (replaces the 14th tsumo tile when full); click hand or visible tiles to remove",
   targetHand: (n) => "Hand " + n + "/14", targetVisible: (n) => "Visible " + n,
   undo: "Undo", clear: "Clear", suitNames: ["Man", "Pin", "Sou", "Hon"],
   mpszHandPh: "Hand MPSZ (e.g. 456m24p45s1122233z)", mpszVisPh: "Visible (e.g. 3p5m)", mpszApply: "Sync",
   resultTitle14: "WWYD Discard Rankings", resultTitle13: "13-Tile Improving Draws",
   visibleLabel: "Visible:", visibleNone: "None (switch to Visible to add)",
   waitingPrompt: (h) => h + " tiles selected — add up to 13 or 14 tiles to analyze.",
   handEmptyHint: "Click tiles in the 37-tile picker above to build a hand", kindsUnit: "kinds", tilesUnit: "tiles",
   settingsTitle: "Table Settings & Keys", feltLabel: "Table Felt", feltNavy: "Deep Navy", feltJade: "Classic Jade",
   red5Label: "Aka-Dora (Red 5)", on: "On", off: "Off", langLabel: "Language", statsLabel: "Session Stats",
   statsSummary: (h, tot, s) => tot > 0 ? Math.round((h / tot) * 100) + "% (" + h + "/" + tot + ") · Streak " + s : "No hands yet",
   kbdSelect: "Select", kbdDiscard: "Discard", kbdNext: "Next", kbdEsc: "Close panel",
  },
 };
 const WWYD_PRESETS = [
  { id: "classic", zh: "经典一向听", en: "1-Shanten", hand: "456m24p45s1122233z", visible: "3p" },
  { id: "pinfu", zh: "平和两面", en: "Pinfu", hand: "23406m3467p45678s", visible: "5m2s" },
  { id: "chiitoi", zh: "七对子", en: "Chiitoi", hand: "1122m3344p5566s17z", visible: "7z" },
  { id: "kokushi", zh: "国士十三面", en: "Kokushi", hand: "129m19p19s1234567z", visible: "" },
  { id: "chinitsu", zh: "赤五清一色", en: "Chinitsu", hand: "11234067889m234p", visible: "1m4m7m" },
 ];
 const NUMBER_NAMES_ZH = ["赤五", "一", "二", "三", "四", "五", "六", "七", "八", "九"];
 const SUIT_NAMES_ZH = { m: "万", p: "筒", s: "索" };
 const HONOR_NAMES = {
  zh: ["東", "南", "西", "北", "白", "發", "中"],
  en: ["East", "South", "West", "North", "White", "Green", "Red"],
 };
 const PALETTE_ROWS = [
  ["1m", "2m", "3m", "4m", "5m", "0m", "6m", "7m", "8m", "9m"],
  ["1p", "2p", "3p", "4p", "5p", "0p", "6p", "7p", "8p", "9p"],
  ["1s", "2s", "3s", "4s", "5s", "0s", "6s", "7s", "8s", "9s"],
  ["1z", "2z", "3z", "4z", "5z", "6z", "7z"],
 ];
 function el(tag, attrs, children) {
  const node = document.createElement(tag);
  if (attrs) {
   for (const k in attrs) {
    if (!Object.prototype.hasOwnProperty.call(attrs, k)) continue;
    const val = attrs[k];
    if (val === undefined || val === null || val === false) continue;
    if (k === "className") node.className = val;
    else if (k === "text") node.textContent = String(val);
    else if (k === "style" && typeof val === "object") {
     for (const sk in val) if (Object.prototype.hasOwnProperty.call(val, sk)) node.style[sk] = val[sk];
    } else if (k.indexOf("on") === 0 && typeof val === "function") node.addEventListener(k.slice(2).toLowerCase(), val);
    else if (val === true) node.setAttribute(k, "");
    else node.setAttribute(k, String(val));
   }
  }
  if (children !== undefined && children !== null) {
   const list = Array.isArray(children) ? children : [children];
   for (let i = 0; i < list.length; i++) {
    const ch = list[i];
    if (ch === undefined || ch === null || ch === false) continue;
    node.appendChild(typeof ch === "string" || typeof ch === "number" ? document.createTextNode(String(ch)) : ch);
   }
  }
  return node;
 }
 const div = (c, content) => el("div", { className: c }, content);
 const span = (c, content) => el("span", { className: c }, content);
 const btnEl = (c, text, onClick, disabled) => el("button", { type: "button", className: c, text, onClick, disabled });
 const clearNode = (n) => { while (n.firstChild) n.removeChild(n.firstChild); };
 function tileName(tok, lang) {
  const rank = tok[0], suit = tok[1];
  if (suit === "z") return HONOR_NAMES[lang][Number(rank) - 1] || tok;
  if (!SUIT_NAMES_ZH[suit]) return tok;
  return lang === "en" ? (rank === "0" ? "Red 5" + suit : tok) : NUMBER_NAMES_ZH[Number(rank)] + SUIT_NAMES_ZH[suit];
 }
 function tileFace(tok) {
  return div("tile-face", [el("img", { src: "assets/tiles/" + tok + ".webp", alt: tileName(tok, state.lang), className: "tile-sprite", draggable: "false" })]);
 }
 function mini3DTile(tok, small) {
  return div("mini-3d-tile" + (small ? " is-sm" : ""), [div("tile-cap"), tileFace(tok)]);
 }
 const state = {
  lang: "zh", felt: "navy", mode: "trainer", redFives: true, settingsOpen: false,
  seed: 2026, handIndex: 0, roundIdx: 0,
  drill: null, chosenIdx: null, trainerHoveredIdx: null, trainerPreviewTile: null,
  trainerShowBacktrack: false, trainerOverlayDismissed: false,
  streak: 0, totalPlayed: 0, totalHits: 0, history: [],
  wwydHand: [], wwydVisible: [], wwydTarget: "hand", wwydUndo: [],
  wwydHoverTile: null, wwydLockedTile: null, wwydShowBacktrack: false, wwydError: "", wwydPresetId: "classic",
 };
 const t = () => I18N[state.lang];
 const shantenClass = (s) => (s < 0 ? "shanten-win" : s === 0 ? "shanten-0" : s === 1 ? "shanten-1" : s === 2 ? "shanten-2" : "shanten-deep");
 const shantenText = (s) => (s < 0 ? t().shantenWin : s === 0 ? t().shantenTenpai : t().shantenN(s));
 const countBadgeClass = (n) => (n >= 4 ? "count-4" : n === 3 ? "count-3" : n === 2 ? "count-2" : "count-1");
 function findDiscardOption(analysis, tileIdx) {
  if (!analysis || !analysis.discards) return null;
  for (let i = 0; i < analysis.discards.length; i++) if (analysis.discards[i].discard === tileIdx) return analysis.discards[i];
  return null;
 }
 function optimalTileSet(analysis) {
  const set = new Set();
  if (!analysis || !analysis.discards) return set;
  for (let i = 0; i < analysis.discards.length; i++) if (analysis.discards[i].best) set.add(analysis.discards[i].discard);
  return set;
 }
 function findTokenInHand(tokens, tileIdx) {
  for (let i = 0; i < tokens.length; i++) if (Solver.codeToTile(tokens[i]) === tileIdx) return tokens[i];
  return null;
 }
 function countUsage(handTokens, visibleTokens) {
  const counts = new Uint8Array(34), reds = { "0m": 0, "0p": 0, "0s": 0 };
  const all = handTokens.concat(visibleTokens);
  for (let i = 0; i < all.length; i++) {
   const tok = all[i];
   counts[Solver.codeToTile(tok)]++;
   if (Solver.isRedToken(tok)) reds[tok]++;
  }
  return { counts, reds };
 }
 function remainingForPalette(tok, usage) {
  const baseRem = 4 - usage.counts[Solver.codeToTile(tok)];
  return Solver.isRedToken(tok) ? Math.min(baseRem, Math.max(0, 1 - usage.reds[tok])) : Math.max(0, baseRem);
 }
 function dealTrainerHand(seed) {
  state.seed = seed;
  state.drill = Solver.generateDrill(seed, state.redFives);
  state.chosenIdx = null;
  state.trainerHoveredIdx = null;
  state.trainerPreviewTile = null;
  state.trainerShowBacktrack = false;
  state.trainerOverlayDismissed = false;
 }
 function pushWWYDUndo() {
  state.wwydUndo.push({ hand: state.wwydHand.slice(), visible: state.wwydVisible.slice() });
  if (state.wwydUndo.length > 40) state.wwydUndo.shift();
 }
 function loadWWYDPreset(presetId) {
  const found = WWYD_PRESETS.find((p) => p.id === presetId) || WWYD_PRESETS[0];
  pushWWYDUndo();
  state.wwydHand = Solver.parseTiles(found.hand).tokens;
  state.wwydVisible = Solver.parseTiles(found.visible).tokens;
  state.wwydHoverTile = null; state.wwydLockedTile = null;
  state.wwydShowBacktrack = false; state.wwydError = ""; state.wwydPresetId = found.id;
 }
 function computeWWYDAnalysis() {
  if (state.wwydHand.length !== 13 && state.wwydHand.length !== 14) return null;
  try { return Solver.analyzeHandFlexible(state.wwydHand.join(""), state.wwydVisible.join("")); }
  catch (err) { state.wwydError = err.message; return null; }
 }
 function buildTileWalls() {
  const fill = (id, cls, count) => {
   const node = document.getElementById(id);
   if (node.childNodes.length === 0) for (let i = 0; i < count; i++) node.appendChild(div(cls));
  };
  fill("wall-top", "w-top-tile", 15);
  fill("wall-left", "w-side-tile", 15);
  fill("wall-right", "w-side-tile", 15);
 }
 function renderUkeireStrip(ukeireTiles) {
  const strip = div("ukeire-strip");
  if (!ukeireTiles || ukeireTiles.length === 0) {
   strip.appendChild(span("no-ukeire-note", t().noImproving));
   return strip;
  }
  for (let i = 0; i < ukeireTiles.length; i++) {
   const u = ukeireTiles[i];
   strip.appendChild(el("div", { className: "ukeire-chip", title: tileName(u.code, state.lang) + " ×" + u.remaining }, [
    mini3DTile(u.code, true),
    span("count-pill " + countBadgeClass(u.remaining), "×" + u.remaining),
   ]));
  }
  return strip;
 }
 function renderRankingBlock(analysis, options) {
  const tr = t(), discards = analysis.discards || [];
  if (discards.length === 0) return div("no-ukeire-note", tr.noImproving);
  const bestShanten = discards[0].shanten, maxUkeire = Math.max(1, discards[0].ukeire_count);
  const sameShanten = [], backtrack = [];
  for (let i = 0; i < discards.length; i++) {
   (discards[i].shanten <= bestShanten ? sameShanten : backtrack).push({ item: discards[i], rank: i + 1 });
  }
  function buildRow(entry, isBacktrack) {
   const d = entry.item;
   const tok = findTokenInHand(options.handTokens, d.discard) || d.discard_code;
   const isPicked = options.pickedTile !== null && options.pickedTile === d.discard;
   const isFocused = options.focusedTile !== null && options.focusedTile === d.discard;
   const cls = ["candidate-row"];
   if (d.best) cls.push("is-best");
   if (isFocused) cls.push("is-focused");
   if (isBacktrack) cls.push("is-backtrack");
   const badges = [d.best ? span("rank-badge rank-best", tr.rankOptimal) : span("rank-badge rank-normal", "#" + entry.rank)];
   if (isPicked) badges.push(span("rank-badge rank-picked", tr.rankPicked));
   const pct = Math.min(100, Math.round((d.ukeire_count / maxUkeire) * 100));
   return el("button", { type: "button", className: cls.join(" "), onClick: () => options.onSelectTile(d.discard) }, [
    div("cand-rank-col", badges),
    mini3DTile(tok, true),
    div("cand-body", [
     div("cand-top", [
      span("well-shanten " + shantenClass(d.shanten), shantenText(d.shanten)),
      span("cand-num", d.ukeire_count + " " + tr.tilesUnit + " · " + d.ukeire_tiles.length + (state.lang === "en" ? " " : "") + tr.kindsUnit),
     ]),
     div("ukeire-bar-track", [el("div", { className: "ukeire-bar-fill", style: { width: pct + "%" } })]),
    ]),
   ]);
  }
  const wrap = el("div");
  const list = div("ranking-list");
  for (let i = 0; i < sameShanten.length; i++) list.appendChild(buildRow(sameShanten[i], false));
  wrap.appendChild(list);
  if (backtrack.length > 0) {
   wrap.appendChild(btnEl("backtrack-toggle", tr.backtrackToggle(backtrack.length, options.showBacktrack), options.onToggleBacktrack));
   if (options.showBacktrack) {
    const bList = div("ranking-list");
    bList.style.marginTop = "5px";
    for (let j = 0; j < backtrack.length; j++) bList.appendChild(buildRow(backtrack[j], true));
    wrap.appendChild(bList);
   }
  }
  return wrap;
 }
 function renderChrome(wwydAnalysis) {
  const tr = t(), app = document.getElementById("app");
  app.setAttribute("data-felt", state.felt);
  app.setAttribute("data-mode", state.mode);
  document.documentElement.lang = state.lang === "zh" ? "zh-CN" : "en";
  document.getElementById("seat-name-top").textContent = tr.seatNames.top;
  document.getElementById("seat-name-left").textContent = tr.seatNames.left;
  document.getElementById("seat-name-right").textContent = tr.seatNames.right;
  document.getElementById("seat-name-self").textContent = tr.seatNames.self;
  const tabTrainer = document.getElementById("tab-trainer"), tabWWYD = document.getElementById("tab-wwyd");
  tabTrainer.textContent = tr.tabTrainer; tabWWYD.textContent = tr.tabWWYD;
  tabTrainer.classList.toggle("is-active", state.mode === "trainer");
  tabWWYD.classList.toggle("is-active", state.mode === "wwyd");
  tabTrainer.setAttribute("aria-selected", String(state.mode === "trainer"));
  tabWWYD.setAttribute("aria-selected", String(state.mode === "wwyd"));
  document.getElementById("btn-next").textContent = state.mode === "trainer" ? tr.nextHand : tr.random14;
  document.getElementById("btn-felt-swatch").className = "felt-swatch " + (state.felt === "navy" ? "swatch-navy" : "swatch-jade");
  const btnSet = document.getElementById("btn-settings");
  btnSet.classList.toggle("is-active", state.settingsOpen);
  btnSet.setAttribute("aria-expanded", String(state.settingsOpen));
  const wwydBadge = document.getElementById("wwyd-top-badge");
  wwydBadge.classList.toggle("is-hidden", state.mode !== "wwyd");
  wwydBadge.textContent = tr.subWWYD(state.redFives);
  const railRed = document.getElementById("rail-red5");
  railRed.classList.toggle("is-on", state.redFives);
  railRed.setAttribute("aria-pressed", String(state.redFives));
  document.getElementById("rail-red5-txt").textContent = tr.redShort;
  document.getElementById("rail-felt-dot").className = "rail-dot " + (state.felt === "navy" ? "dot-navy" : "dot-jade");
  document.getElementById("rail-felt-txt").textContent = state.felt === "navy" ? tr.feltNavyShort : tr.feltJadeShort;
  document.getElementById("rail-streak").textContent = String(state.streak);
  document.getElementById("rail-rate").textContent = state.totalPlayed > 0 ? Math.round((state.totalHits / state.totalPlayed) * 100) + "%" : "—";
  let doraInd = "5m", wallLeft = 70, shanten = null;
  if (state.mode === "trainer" && state.drill) {
   doraInd = state.drill.doraIndicator;
   wallLeft = state.chosenIdx !== null ? 69 : 70;
   shanten = state.drill.analysis.shanten;
  } else {
   doraInd = state.wwydVisible.length > 0 ? state.wwydVisible[0] : "5p";
   wallLeft = Math.max(0, 122 - state.wwydHand.length - state.wwydVisible.length);
   if (wwydAnalysis) shanten = wwydAnalysis.shanten;
  }
  const deadWall = document.getElementById("dead-wall");
  clearNode(deadWall);
  const revealed = div("dora-slot is-revealed", [tileFace(doraInd)]);
  revealed.setAttribute("title", tileName(doraInd, state.lang));
  deadWall.appendChild(revealed);
  for (let i = 0; i < 4; i++) deadWall.appendChild(div("dora-slot is-back"));
  document.getElementById("dora-actual-badge").textContent = tr.doraActual + " " + tileName(Solver.doraFromIndicator(doraInd), state.lang);
  document.getElementById("dora-subline").textContent = tr.subTrainer(state.redFives);
  const winds = tr.seatWinds, base = state.roundIdx % 4, cornerIds = ["wind-bl", "wind-br", "wind-tr", "wind-tl"];
  for (let i = 0; i < 4; i++) {
   const wIdx = (base + i) % 4, wNode = document.getElementById(cornerIds[i]);
   wNode.textContent = winds[wIdx];
   wNode.classList.toggle("is-dealer", wIdx === 0);
  }
  document.getElementById("round-label").textContent = tr.roundPrefix[state.roundIdx % tr.roundPrefix.length];
  document.getElementById("wall-left-val").textContent = "×" + wallLeft;
  const shBadge = document.getElementById("shanten-badge");
  if (shanten === null) {
   shBadge.className = "well-shanten shanten-deep"; shBadge.textContent = state.wwydHand.length + "/14";
  } else {
   shBadge.className = "well-shanten " + shantenClass(shanten); shBadge.textContent = shantenText(shanten);
  }
 }
 function renderRiver() {
  const riverBottom = document.getElementById("river-bottom");
  clearNode(riverBottom);
  if (state.mode === "trainer") {
   if (state.chosenIdx === null || !state.drill) return;
   const chosenTok = state.drill.tokens[state.chosenIdx];
   const opt = findDiscardOption(state.drill.analysis, Solver.codeToTile(chosenTok));
   riverBottom.appendChild(el("button", {
    type: "button",
    className: "river-tile " + (opt && opt.best ? "is-best-cut" : "is-sub-cut"),
    title: tileName(chosenTok, state.lang),
    onClick: () => { state.trainerOverlayDismissed = false; renderAll(); },
   }, [tileFace(chosenTok), div("tile-under")]));
   return;
  }
  for (let i = 0; i < state.wwydVisible.length; i++) {
   const idx = i, tok = state.wwydVisible[idx];
   riverBottom.appendChild(el("button", {
    type: "button", className: "river-tile is-removable", title: tileName(tok, state.lang),
    onClick: () => { pushWWYDUndo(); state.wwydVisible.splice(idx, 1); state.wwydError = ""; renderAll(); },
   }, [tileFace(tok), div("tile-under")]));
  }
 }
 function renderHandRow(wwydAnalysis) {
  const tr = t(), row = document.getElementById("hand-row");
  clearNode(row);
  const isTrainer = state.mode === "trainer";
  const tokens = isTrainer ? (state.drill ? state.drill.tokens : []) : state.wwydHand;
  if (tokens.length === 0) { row.appendChild(div("hand-empty-slot", tr.handEmptyHint)); return; }
  const analysis = isTrainer ? (state.drill ? state.drill.analysis : null) : (wwydAnalysis && wwydAnalysis.mode === 14 ? wwydAnalysis : null);
  const showOptimal = isTrainer ? state.chosenIdx !== null : (analysis !== null && analysis.shanten >= 0);
  const optSet = showOptimal ? optimalTileSet(analysis) : new Set();
  for (let i = 0; i < tokens.length; i++) {
   const idx = i, tok = tokens[idx], tileIdx = Solver.codeToTile(tok);
   const cls = ["hand-tile"];
   if (tokens.length === 14 && idx === 13) cls.push("is-tsumo");
   if (showOptimal && optSet.has(tileIdx)) cls.push("is-optimal");
   if (isTrainer && state.chosenIdx === idx) cls.push("is-discarded");
   if (isTrainer && state.trainerHoveredIdx === idx) cls.push("is-hovered");
   if (!isTrainer) {
    cls.push("is-removable");
    if (state.wwydHoverTile === tileIdx || (state.wwydHoverTile === null && state.wwydLockedTile === tileIdx)) cls.push("is-hovered");
   }
   const kids = [div("tile-cap"), tileFace(tok)];
   const hasTopTag = (showOptimal && optSet.has(tileIdx)) || (isTrainer && state.chosenIdx === idx);
   if (!hasTopTag) kids.push(span("tile-hover-tip", tileName(tok, state.lang)));
   if (showOptimal && optSet.has(tileIdx)) kids.push(el("span", { className: "tile-crown", text: "★ " + tr.crownOptimal, "aria-hidden": "true" }));
   if (isTrainer && state.chosenIdx === idx) kids.push(el("span", { className: "tile-cut-mark", text: tr.markCut, "aria-hidden": "true" }));
   if (!isTrainer) kids.push(el("span", { className: "tile-remove-dot", text: "×", "aria-hidden": "true" }));
   row.appendChild(el("button", {
    type: "button", role: "listitem", className: cls.join(" "),
    "data-idx": String(idx), "data-tile": tok, "aria-label": tileName(tok, state.lang),
    onMouseenter: () => {
     if (isTrainer) {
      if (state.chosenIdx !== null && state.trainerHoveredIdx !== idx) { state.trainerHoveredIdx = idx; renderTrainerOverlay(); }
     } else if (state.wwydHoverTile !== tileIdx) { state.wwydHoverTile = tileIdx; renderWWYDOverlay(wwydAnalysis); }
    },
    onMouseleave: () => {
     if (isTrainer) {
      if (state.chosenIdx !== null && state.trainerHoveredIdx === idx) { state.trainerHoveredIdx = null; renderTrainerOverlay(); }
     } else if (state.wwydHoverTile === tileIdx) { state.wwydHoverTile = null; renderWWYDOverlay(wwydAnalysis); }
    },
    onClick: () => {
     if (isTrainer) {
      if (state.chosenIdx === null) commitTrainerDiscard(idx);
      else { state.trainerPreviewTile = tileIdx; state.trainerOverlayDismissed = false; renderAll(); }
     } else {
      pushWWYDUndo(); state.wwydHand.splice(idx, 1);
      state.wwydHoverTile = null; state.wwydLockedTile = null; state.wwydError = ""; renderAll();
     }
    },
   }, kids));
  }
 }
 function commitTrainerDiscard(idx) {
  if (!state.drill || state.chosenIdx !== null) return;
  state.chosenIdx = idx; state.trainerOverlayDismissed = false;
  const opt = findDiscardOption(state.drill.analysis, Solver.codeToTile(state.drill.tokens[idx]));
  const isHit = Boolean(opt && opt.best);
  state.totalPlayed++;
  if (isHit) { state.totalHits++; state.streak++; } else { state.streak = 0; }
  state.history.push(isHit);
  if (state.history.length > 16) state.history.shift();
  renderAll();
 }
 function renderSettingsPopover() {
  const pop = document.getElementById("settings-popover");
  pop.classList.toggle("is-hidden", !state.settingsOpen);
  if (!state.settingsOpen) return;
  clearNode(pop);
  const tr = t();
  pop.appendChild(div("pop-head", [
   span("pop-title", tr.settingsTitle),
   btnEl("pop-close", "×", () => { state.settingsOpen = false; renderAll(); }),
  ]));
  pop.appendChild(div("pop-row", [
   span("pop-label", tr.feltLabel),
   div("seg-group", [
    btnEl("seg-btn" + (state.felt === "navy" ? " is-active" : ""), tr.feltNavy, () => { state.felt = "navy"; renderAll(); }),
    btnEl("seg-btn" + (state.felt === "jade" ? " is-active" : ""), tr.feltJade, () => { state.felt = "jade"; renderAll(); }),
   ]),
  ]));
  pop.appendChild(div("pop-row", [
   span("pop-label", tr.red5Label),
   div("seg-group", [
    btnEl("seg-btn" + (state.redFives ? " is-active" : ""), tr.on, () => { if (!state.redFives) toggleRed5(); }),
    btnEl("seg-btn" + (!state.redFives ? " is-active" : ""), tr.off, () => { if (state.redFives) toggleRed5(); }),
   ]),
  ]));
  pop.appendChild(div("pop-row", [
   span("pop-label", tr.langLabel),
   div("seg-group", [
    btnEl("seg-btn" + (state.lang === "zh" ? " is-active" : ""), "中文", () => { state.lang = "zh"; renderAll(); }),
    btnEl("seg-btn" + (state.lang === "en" ? " is-active" : ""), "EN", () => { state.lang = "en"; renderAll(); }),
   ]),
  ]));
  pop.appendChild(div("pop-row", [
   span("pop-label", tr.statsLabel),
   span("cand-num", tr.statsSummary(state.totalHits, state.totalPlayed, state.streak)),
  ]));
  if (state.history.length > 0) {
   pop.appendChild(div("history-strip", state.history.map((h) => span("hist-dot " + (h ? "is-hit" : "is-miss")))));
  }
  pop.appendChild(div("pop-kbd-box", [
   span("kbd-chip", [span("kbd-key", "←/→"), tr.kbdSelect]),
   span("kbd-chip", [span("kbd-key", "Enter"), tr.kbdDiscard]),
   span("kbd-chip", [span("kbd-key", "N"), tr.kbdNext]),
   span("kbd-chip", [span("kbd-key", "Esc"), tr.kbdEsc]),
  ]));
 }
 function renderTrainerOverlay() {
  const box = document.getElementById("trainer-overlay");
  const visible = state.mode === "trainer" && state.drill && state.chosenIdx !== null && !state.trainerOverlayDismissed;
  box.classList.toggle("is-hidden", !visible);
  if (!visible) return;
  clearNode(box);
  const tr = t(), analysis = state.drill.analysis, bestOpt = analysis.discards[0];
  const chosenTok = state.drill.tokens[state.chosenIdx], chosenTile = Solver.codeToTile(chosenTok);
  const chosenOpt = findDiscardOption(analysis, chosenTile);
  let previewTile = chosenTile, previewTok = chosenTok;
  if (state.trainerHoveredIdx !== null) {
   previewTok = state.drill.tokens[state.trainerHoveredIdx];
   previewTile = Solver.codeToTile(previewTok);
  } else if (state.trainerPreviewTile !== null) {
   previewTile = state.trainerPreviewTile;
   previewTok = findTokenInHand(state.drill.tokens, previewTile) || Solver.tileToCode(previewTile);
  }
  const previewOpt = findDiscardOption(analysis, previewTile) || chosenOpt;
  let verdictNode;
  if (chosenOpt && chosenOpt.best) verdictNode = span("verdict-pill verdict-optimal", tr.verdictOptimal);
  else if (chosenOpt) {
   const shDelta = chosenOpt.shanten - bestOpt.shanten, ukDelta = bestOpt.ukeire_count - chosenOpt.ukeire_count;
   verdictNode = span("verdict-pill verdict-suboptimal", shDelta > 0 ? tr.verdictBacktrack(shDelta) : tr.verdictSuboptimal(ukDelta));
  }
  box.appendChild(div("ov-header", [verdictNode, btnEl("pop-close", "×", () => { state.trainerOverlayDismissed = true; renderTrainerOverlay(); })]));
  box.appendChild(div("ov-preview-box", [
   div("ov-cut-row", [
    mini3DTile(previewTok, false),
    div("ov-cut-meta", [
     span("ov-cut-title", tr.cutPrefix + tileName(previewTok, state.lang) + " → " + shantenText(previewOpt.shanten)),
     span("ov-cut-sub", tr.ukeireSummary(previewOpt.ukeire_count, previewOpt.ukeire_tiles.length)),
    ]),
   ]),
   renderUkeireStrip(previewOpt.ukeire_tiles),
  ]));
  box.appendChild(div("ov-scroll", [
   renderRankingBlock(analysis, {
    handTokens: state.drill.tokens, pickedTile: chosenTile, focusedTile: state.trainerPreviewTile,
    showBacktrack: state.trainerShowBacktrack,
    onSelectTile: (tileIdx) => { state.trainerPreviewTile = tileIdx; renderTrainerOverlay(); },
    onToggleBacktrack: () => { state.trainerShowBacktrack = !state.trainerShowBacktrack; renderTrainerOverlay(); },
   }),
  ]));
  box.appendChild(div("ov-footer", [
   btnEl("btn-ghost", tr.retryHand, () => { state.chosenIdx = null; state.trainerPreviewTile = null; renderAll(); }),
   btnEl("btn-ghost", tr.openInWWYD, () => {
    pushWWYDUndo();
    state.wwydHand = state.drill.tokens.slice(); state.wwydVisible = state.drill.visibleTokens.slice();
    state.wwydHoverTile = null; state.wwydLockedTile = null; state.wwydPresetId = ""; state.mode = "wwyd"; renderAll();
   }),
   btnEl("btn-gold", tr.nextHand, nextHandAction),
  ]));
 }
 function renderWWYDOverlay(wwydAnalysis) {
  const deck = document.getElementById("wwyd-overlay");
  deck.classList.toggle("is-hidden", state.mode !== "wwyd");
  if (state.mode !== "wwyd") return;
  clearNode(deck);
  const tr = t(), usage = countUsage(state.wwydHand, state.wwydVisible);
  const pickerCard = div("wwyd-card");
  pickerCard.appendChild(div("wwyd-head", [
   el("h2", { className: "wwyd-title", text: tr.pickerTitle }),
   div("seg-group", [
    btnEl("seg-btn" + (state.wwydTarget === "hand" ? " is-active" : ""), tr.targetHand(state.wwydHand.length), () => { state.wwydTarget = "hand"; renderAll(); }),
    btnEl("seg-btn" + (state.wwydTarget === "visible" ? " is-active" : ""), tr.targetVisible(state.wwydVisible.length), () => { state.wwydTarget = "visible"; renderAll(); }),
   ]),
  ]));
  const pickerBody = div("wwyd-body");
  pickerBody.appendChild(div("picker-bar", [
   div("preset-row", WWYD_PRESETS.map((p) => btnEl("preset-chip" + (state.wwydPresetId === p.id ? " is-active" : ""), p[state.lang], () => { loadWWYDPreset(p.id); renderAll(); }))),
   div("preset-row", [
    btnEl("btn-ghost", tr.undo, () => {
     const prev = state.wwydUndo.pop(); if (!prev) return;
     state.wwydHand = prev.hand; state.wwydVisible = prev.visible;
     state.wwydHoverTile = null; state.wwydLockedTile = null; state.wwydError = ""; renderAll();
    }, state.wwydUndo.length === 0),
    btnEl("btn-ghost", tr.clear, () => {
     pushWWYDUndo();
     if (state.wwydTarget === "hand") state.wwydHand = []; else state.wwydVisible = [];
     state.wwydHoverTile = null; state.wwydLockedTile = null; state.wwydPresetId = ""; state.wwydError = ""; renderAll();
    }),
   ]),
  ]));
  const grid = div("palette-grid");
  for (let s = 0; s < PALETTE_ROWS.length; s++) {
   const suitTokens = PALETTE_ROWS[s], tilesWrap = div("palette-tiles");
   for (let i = 0; i < suitTokens.length; i++) {
    const tok = suitTokens[i], rem = remainingForPalette(tok, usage), disabled = rem <= 0;
    const remClass = "pal-rem" + (rem === 0 ? " is-zero" : rem === 1 ? " is-low" : "");
    tilesWrap.appendChild(el("button", {
     type: "button", className: "pal-tile" + (Solver.isRedToken(tok) ? " is-red5" : ""),
     disabled, title: tileName(tok, state.lang) + " (" + rem + ")", "aria-label": tileName(tok, state.lang),
     onClick: () => {
      if (disabled) return;
      pushWWYDUndo();
      if (state.wwydTarget === "hand") {
       if (state.wwydHand.length >= 14) state.wwydHand[13] = tok;
       else { state.wwydHand.push(tok); if (state.wwydHand.length <= 13) state.wwydHand = Solver.sortTokens(state.wwydHand); }
      } else state.wwydVisible.push(tok);
      state.wwydPresetId = ""; state.wwydError = ""; state.wwydLockedTile = null; renderAll();
     },
    }, [div("tile-cap"), tileFace(tok), span(remClass, String(rem))]));
   }
   grid.appendChild(div("palette-row", [span("suit-tag", tr.suitNames[s]), tilesWrap]));
  }
  pickerBody.appendChild(grid);
  const handInput = el("input", { type: "text", className: "mpsz-input", value: Solver.formatTokensMPSZ(state.wwydHand), placeholder: tr.mpszHandPh, "aria-label": tr.mpszHandPh });
  const visInput = el("input", { type: "text", className: "mpsz-input", value: Solver.formatTokensMPSZ(state.wwydVisible), placeholder: tr.mpszVisPh, "aria-label": tr.mpszVisPh });
  function applyMPSZ() {
   try {
    const ph = Solver.parseTiles(handInput.value), pv = Solver.parseTiles(visInput.value);
    if (ph.total > 14) throw new Error("Hand cannot exceed 14 tiles");
    for (let k = 0; k < 34; k++) if (ph.counts[k] + pv.counts[k] > 4) throw new Error("Exceeds 4 copies of " + Solver.tileToCode(k));
    pushWWYDUndo();
    state.wwydHand = ph.tokens; state.wwydVisible = pv.tokens;
    state.wwydError = ""; state.wwydPresetId = ""; state.wwydLockedTile = null; renderAll();
   } catch (err) { state.wwydError = err.message; renderAll(); }
  }
  handInput.addEventListener("keydown", (e) => { if (e.key === "Enter") applyMPSZ(); });
  visInput.addEventListener("keydown", (e) => { if (e.key === "Enter") applyMPSZ(); });
  pickerBody.appendChild(div("mpsz-bar", [handInput, visInput, btnEl("btn-gold", tr.mpszApply, applyMPSZ)]));
  if (state.wwydError) pickerBody.appendChild(div("mpsz-error", state.wwydError));
  pickerBody.appendChild(div("picker-tip", tr.pickerTip));
  pickerCard.appendChild(pickerBody);
  deck.appendChild(pickerCard);
  const resCard = div("wwyd-card"), hasDraw = Boolean(wwydAnalysis && wwydAnalysis.mode === 14);
  resCard.appendChild(div("wwyd-head", [
   el("h2", { className: "wwyd-title", text: hasDraw ? tr.resultTitle14 : tr.resultTitle13 }),
   wwydAnalysis ? span("well-shanten " + shantenClass(wwydAnalysis.shanten), shantenText(wwydAnalysis.shanten)) : span("well-shanten shanten-deep", state.wwydHand.length + "/14"),
  ]));
  const resBody = div("wwyd-body");
  const visKids = [span("vis-label", tr.visibleLabel)];
  if (state.wwydVisible.length === 0) visKids.push(span("no-ukeire-note", tr.visibleNone));
  else {
   for (let i = 0; i < state.wwydVisible.length; i++) {
    const idx = i, tok = state.wwydVisible[idx];
    visKids.push(el("button", {
     type: "button", className: "vis-tile-btn", title: tileName(tok, state.lang),
     onClick: () => { pushWWYDUndo(); state.wwydVisible.splice(idx, 1); state.wwydError = ""; renderAll(); },
    }, [mini3DTile(tok, true)]));
   }
  }
  resBody.appendChild(div("vis-strip", visKids));
  if (!wwydAnalysis) {
   resBody.appendChild(div("wwyd-waiting", [el("span", { text: tr.waitingPrompt(state.wwydHand.length) }), btnEl("btn-gold", tr.random14, nextHandAction)]));
  } else if (wwydAnalysis.mode === 13) {
   resBody.appendChild(div("ov-preview-box", [
    span("ov-cut-sub", tr.ukeireSummary(wwydAnalysis.ukeire_count, wwydAnalysis.ukeire_tiles.length)),
    renderUkeireStrip(wwydAnalysis.ukeire_tiles),
   ]));
  } else {
   const activeTile = state.wwydHoverTile !== null ? state.wwydHoverTile : state.wwydLockedTile !== null ? state.wwydLockedTile : wwydAnalysis.discards[0].discard;
   const opt = findDiscardOption(wwydAnalysis, activeTile) || wwydAnalysis.discards[0];
   const tok = findTokenInHand(state.wwydHand, opt.discard) || opt.discard_code;
   resBody.appendChild(div("ov-preview-box", [
    div("ov-cut-row", [
     mini3DTile(tok, false),
     div("ov-cut-meta", [
      span("ov-cut-title", tr.cutPrefix + tileName(tok, state.lang) + " → " + shantenText(opt.shanten)),
      span("ov-cut-sub", tr.ukeireSummary(opt.ukeire_count, opt.ukeire_tiles.length)),
     ]),
     opt.best ? span("verdict-pill verdict-optimal", tr.rankOptimal) : null,
    ]),
    renderUkeireStrip(opt.ukeire_tiles),
   ]));
   resBody.appendChild(renderRankingBlock(wwydAnalysis, {
    handTokens: state.wwydHand, pickedTile: null, focusedTile: state.wwydLockedTile, showBacktrack: state.wwydShowBacktrack,
    onSelectTile: (tileIdx) => { state.wwydLockedTile = state.wwydLockedTile === tileIdx ? null : tileIdx; renderAll(); },
    onToggleBacktrack: () => { state.wwydShowBacktrack = !state.wwydShowBacktrack; renderAll(); },
   }));
  }
  resCard.appendChild(resBody);
  deck.appendChild(resCard);
 }
 function renderAll() {
  const wwydAnalysis = state.mode === "wwyd" ? computeWWYDAnalysis() : null;
  buildTileWalls();
  renderChrome(wwydAnalysis);
  renderRiver();
  renderHandRow(wwydAnalysis);
  renderSettingsPopover();
  renderTrainerOverlay();
  renderWWYDOverlay(wwydAnalysis);
 }
 function nextHandAction() {
  state.handIndex++; state.roundIdx = (state.roundIdx + 1) % 8;
  const nextSeed = (state.seed * 1103515245 + 12345 + state.handIndex * 97) >>> 0;
  if (state.mode === "trainer") dealTrainerHand(nextSeed);
  else {
   const drill = Solver.generateDrill(nextSeed, state.redFives);
   pushWWYDUndo();
   state.wwydHand = drill.tokens.slice(); state.wwydVisible = drill.visibleTokens.slice();
   state.wwydPresetId = ""; state.wwydHoverTile = null; state.wwydLockedTile = null; state.wwydError = "";
  }
  renderAll();
 }
 const toggleFelt = () => { state.felt = state.felt === "navy" ? "jade" : "navy"; renderAll(); };
 const toggleRed5 = () => { state.redFives = !state.redFives; if (state.mode === "trainer") dealTrainerHand(state.seed); renderAll(); };
 const toggleSettings = () => { state.settingsOpen = !state.settingsOpen; renderAll(); };
 function bindEvents() {
  document.getElementById("tab-trainer").addEventListener("click", () => { state.mode = "trainer"; state.settingsOpen = false; renderAll(); });
  document.getElementById("tab-wwyd").addEventListener("click", () => { state.mode = "wwyd"; state.settingsOpen = false; renderAll(); });
  document.getElementById("btn-next").addEventListener("click", nextHandAction);
  document.getElementById("btn-felt").addEventListener("click", toggleFelt);
  document.getElementById("btn-settings").addEventListener("click", toggleSettings);
  document.getElementById("rail-red5").addEventListener("click", toggleRed5);
  document.getElementById("rail-felt").addEventListener("click", toggleFelt);
  document.getElementById("rail-help").addEventListener("click", toggleSettings);
  document.addEventListener("keydown", (ev) => {
   if (ev.target && (ev.target.tagName === "INPUT" || ev.target.tagName === "TEXTAREA")) return;
   if (ev.key === "Escape") {
    if (state.settingsOpen) { state.settingsOpen = false; renderAll(); }
    else if (state.mode === "trainer" && state.chosenIdx !== null && !state.trainerOverlayDismissed) { state.trainerOverlayDismissed = true; renderTrainerOverlay(); }
    return;
   }
   if (state.mode !== "trainer" || !state.drill) return;
   if (ev.key === "n" || ev.key === "N") { nextHandAction(); return; }
   if (ev.key === "ArrowLeft" || ev.key === "ArrowRight") {
    ev.preventDefault();
    const len = state.drill.tokens.length, cur = state.trainerHoveredIdx === null ? 0 : state.trainerHoveredIdx;
    state.trainerHoveredIdx = ev.key === "ArrowRight" ? (cur + 1) % len : (cur - 1 + len) % len;
    renderAll();
    return;
   }
   if ((ev.key === "Enter" || ev.key === " ") && state.chosenIdx === null && state.trainerHoveredIdx !== null) {
    ev.preventDefault();
    commitTrainerDiscard(state.trainerHoveredIdx);
   }
  });
 }
 function applyQueryParams() {
  if (typeof window === "undefined" || !window.location || !window.location.search) return;
  const params = new URLSearchParams(window.location.search);
  if (params.get("lang") === "en") state.lang = "en";
  if (params.get("lang") === "zh") state.lang = "zh";
  if (params.get("felt") === "jade") state.felt = "jade";
  if (params.get("felt") === "navy") state.felt = "navy";
  if (params.get("red5") === "0") state.redFives = false;
  if (params.get("settings") === "1") state.settingsOpen = true;
  const seedParam = params.get("seed");
  if (seedParam && /^\d+$/.test(seedParam)) state.seed = parseInt(seedParam, 10);
  dealTrainerHand(state.seed);
  loadWWYDPreset(params.get("preset") || "classic");
  state.wwydUndo = [];
  if (params.get("mode") === "wwyd") {
   state.mode = "wwyd";
   const h = params.get("hand");
   if (h) {
    try {
     state.wwydHand = Solver.parseTiles(h).tokens;
     state.wwydVisible = Solver.parseTiles(params.get("visible") || "").tokens;
     state.wwydPresetId = "";
    } catch (_) { /* Keep preset fallback */ }
   }
  } else {
   state.mode = "trainer";
   const hp = params.get("hover");
   if (hp && /^\d+$/.test(hp)) {
    const hi = parseInt(hp, 10);
    if (hi >= 0 && hi < state.drill.tokens.length) state.trainerHoveredIdx = hi;
   }
   const dp = params.get("discard");
   if (dp && /^\d+$/.test(dp)) {
    const di = parseInt(dp, 10);
    if (di >= 0 && di < state.drill.tokens.length) { commitTrainerDiscard(di); return; }
   }
  }
 }
 function boot() {
  bindEvents();
  dealTrainerHand(state.seed);
  loadWWYDPreset("classic");
  state.wwydUndo = [];
  applyQueryParams();
  renderAll();
 }
 if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", boot);
 else boot();
})();
