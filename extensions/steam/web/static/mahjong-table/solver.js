/* Pure offline deterministic Riichi Mahjong shanten, ukeire, and WWYD solver.
 * Exact algorithmic parity with extensions/steam/mahjong_engine.go.
 * Zero external dependencies, zero network/eval/layout APIs.
 */
(function (root) {
  "use strict";

  const TILE_TYPES = 34;
  const COPIES = 4;
  const HAND_SIZE = 14;
  const SUITS = "mpsz";
  const EMPTY_MISSING = HAND_SIZE + 1;

  function tileToCode(tile) {
    return String((tile % 9) + 1) + SUITS[Math.floor(tile / 9)];
  }

  function codeToTile(token) {
    if (typeof token !== "string" || token.length !== 2) {
      throw new Error("invalid tile token: " + token);
    }
    const digitChar = token.charCodeAt(0);
    const suitIdx = SUITS.indexOf(token[1]);
    if (digitChar < 48 || digitChar > 57 || suitIdx < 0) {
      throw new Error("invalid tile token: " + token);
    }
    let digit = digitChar - 48;
    if (suitIdx === 3 && (digit === 0 || digit > 7)) {
      throw new Error("honors must be numbered 1z-7z");
    }
    if (digit === 0) {
      digit = 5;
    }
    return suitIdx * 9 + digit - 1;
  }

  function isRedToken(token) {
    return token === "0m" || token === "0p" || token === "0s";
  }

  function parseTiles(code) {
    if (typeof code !== "string") {
      throw new Error("tile code must be a string");
    }
    const counts = new Uint8Array(TILE_TYPES);
    const tokens = [];
    const pending = [];
    let total = 0;

    for (let i = 0; i < code.length; i++) {
      const ch = code[i];
      if (ch === " " || ch === "\t" || ch === "\n" || ch === "\r") {
        continue;
      }
      const cc = code.charCodeAt(i);
      if (cc >= 48 && cc <= 57) {
        if (total + pending.length >= TILE_TYPES * COPIES) {
          throw new Error("too many Mahjong tiles");
        }
        pending.push(cc - 48);
        continue;
      }
      const suit = SUITS.indexOf(ch);
      if (suit < 0 || pending.length === 0) {
        throw new Error('unexpected "' + ch + '" in MPSZ tile code');
      }
      for (let j = 0; j < pending.length; j++) {
        let digit = pending[j];
        if (suit === 3 && (digit === 0 || digit > 7)) {
          throw new Error("honors must be numbered 1z-7z");
        }
        const tokenDigit = digit;
        if (digit === 0) {
          digit = 5;
        }
        const tile = suit * 9 + digit - 1;
        counts[tile]++;
        if (counts[tile] > COPIES) {
          throw new Error("more than four copies of " + tileToCode(tile));
        }
        tokens.push(String(tokenDigit) + SUITS[suit]);
      }
      total += pending.length;
      pending.length = 0;
    }
    if (pending.length !== 0) {
      throw new Error("missing suit after MPSZ digits");
    }
    return { counts: counts, total: total, tokens: tokens };
  }

  function formatMPSZ(counts) {
    let out = "";
    for (let suit = 0; suit < 4; suit++) {
      const offset = suit * 9;
      const limit = suit === 3 ? 7 : 9;
      let part = "";
      for (let rank = 0; rank < limit; rank++) {
        const n = counts[offset + rank];
        for (let k = 0; k < n; k++) {
          part += String(rank + 1);
        }
      }
      if (part.length > 0) {
        out += part + SUITS[suit];
      }
    }
    return out;
  }

  function tokenSortKey(token) {
    const tile = codeToTile(token);
    // Place red 5 right before regular 5 of the same suit for clean Mahjong Soul sorting.
    return tile * 2 + (isRedToken(token) ? 0 : 1);
  }

  function sortTokens(tokens) {
    return tokens.slice().sort(function (a, b) {
      return tokenSortKey(a) - tokenSortKey(b);
    });
  }

  function formatTokensMPSZ(tokens) {
    const sorted = sortTokens(tokens);
    const bySuit = [[], [], [], []];
    for (let i = 0; i < sorted.length; i++) {
      const tok = sorted[i];
      const suit = SUITS.indexOf(tok[1]);
      bySuit[suit].push(tok[0]);
    }
    let out = "";
    for (let s = 0; s < 4; s++) {
      if (bySuit[s].length > 0) {
        out += bySuit[s].join("") + SUITS[s];
      }
    }
    return out;
  }

  function emptyShape() {
    // Flat arrays of length 10: index = melds * 2 + pair (melds 0..4, pair 0..1)
    const missing = new Uint8Array(10);
    missing.fill(EMPTY_MISSING);
    const improvingLo = new Int32Array(10);
    const improvingHi = new Int32Array(10);
    return { missing: missing, improvingLo: improvingLo, improvingHi: improvingHi };
  }

  function considerCell(shape, idx, candMissing, candLo, candHi) {
    const cur = shape.missing[idx];
    if (candMissing < cur) {
      shape.missing[idx] = candMissing;
      shape.improvingLo[idx] = candLo;
      shape.improvingHi[idx] = candHi;
    } else if (candMissing === cur) {
      shape.improvingLo[idx] |= candLo;
      shape.improvingHi[idx] |= candHi;
    }
  }

  function createSolver() {
    const memo = new Map();

    function suitShape(countsBits, ranks, incoming, next, numbered) {
      // Pack key uniquely into a safe integer (countsBits <= 27 bits, ranks 0..9, incoming 0..8, next 0..4, numbered 0..1)
      const key =
        countsBits * 2048 +
        ranks * 128 +
        incoming * 16 +
        next * 2 +
        (numbered ? 1 : 0);
      const cached = memo.get(key);
      if (cached !== undefined) {
        return cached;
      }

      const cost = emptyShape();
      if (ranks === 0) {
        cost.missing[0] = 0;
        return cost;
      }

      const maxStarts = numbered && ranks >= 3 ? COPIES - incoming : 0;
      const available = countsBits & 7;

      for (let starts = 0; starts <= maxStarts; starts++) {
        const suffix = suitShape(
          countsBits >>> 3,
          ranks - 1,
          next + starts,
          starts,
          numbered
        );
        const used = incoming + starts;
        const missing = used > available ? used - available : 0;
        const pairCost = used + 2 > available ? used + 2 - available : 0;
        const tripletCost = used + 3 > available ? used + 3 - available : 0;

        for (let m = 0; m + starts <= 4; m++) {
          const dstBase = (m + starts) * 2;
          const srcBase = m * 2;

          // Keep rank as-is (pair = 0, pair = 1)
          considerCell(
            cost,
            dstBase,
            suffix.missing[srcBase] + missing,
            (suffix.improvingLo[srcBase] << 1) | (missing > 0 ? 1 : 0),
            0
          );
          considerCell(
            cost,
            dstBase + 1,
            suffix.missing[srcBase + 1] + missing,
            (suffix.improvingLo[srcBase + 1] << 1) | (missing > 0 ? 1 : 0),
            0
          );

          // Form a pair at this rank
          if (used + 2 <= COPIES) {
            considerCell(
              cost,
              dstBase + 1,
              suffix.missing[srcBase] + pairCost,
              (suffix.improvingLo[srcBase] << 1) | (pairCost > 0 ? 1 : 0),
              0
            );
          }

          // Form a triplet at this rank
          if (used + 3 <= COPIES && m + starts < 4) {
            const triBase = (m + starts + 1) * 2;
            considerCell(
              cost,
              triBase,
              suffix.missing[srcBase] + tripletCost,
              (suffix.improvingLo[srcBase] << 1) | (tripletCost > 0 ? 1 : 0),
              0
            );
            considerCell(
              cost,
              triBase + 1,
              suffix.missing[srcBase + 1] + tripletCost,
              (suffix.improvingLo[srcBase + 1] << 1) | (tripletCost > 0 ? 1 : 0),
              0
            );
          }
        }
      }

      memo.set(key, cost);
      return cost;
    }

    function standard(counts) {
      let total = emptyShape();
      total.missing[0] = 0;

      for (let suit = 0; suit < 4; suit++) {
        const start = suit * 9;
        const len = suit === 3 ? 7 : 9;
        let bits = 0;
        for (let i = 0; i < len; i++) {
          bits |= counts[start + i] << (3 * i);
        }
        const local = suitShape(bits, len, 0, 0, suit < 3);
        const next = emptyShape();

        for (let m = 0; m <= 4; m++) {
          for (let add = 0; add <= 4 - m; add++) {
            for (let p = 0; p <= 1; p++) {
              const priorIdx = m * 2 + p;
              const priorMissing = total.missing[priorIdx];
              if (priorMissing >= EMPTY_MISSING) {
                continue;
              }
              const priorLo = total.improvingLo[priorIdx];
              const priorHi = total.improvingHi[priorIdx];
              for (let q = 0; q <= 1 - p; q++) {
                const localIdx = add * 2 + q;
                const localMissing = local.missing[localIdx];
                if (localMissing >= EMPTY_MISSING) {
                  continue;
                }
                const localMask = local.improvingLo[localIdx];
                const candLo = suit < 3 ? priorLo | (localMask << start) : priorLo;
                const candHi = suit === 3 ? priorHi | localMask : priorHi;
                considerCell(
                  next,
                  (m + add) * 2 + (p + q),
                  priorMissing + localMissing,
                  candLo,
                  candHi
                );
              }
            }
          }
        }
        total = next;
      }

      return {
        missing: total.missing[9],
        improvingLo: total.improvingLo[9],
        improvingHi: total.improvingHi[9],
      };
    }

    function specialShanten(counts) {
      let pairs = 0;
      let kinds = 0;
      let orphans = 0;
      let orphanPair = 0;

      for (let tile = 0; tile < TILE_TYPES; tile++) {
        const c = counts[tile];
        if (c === 0) {
          continue;
        }
        kinds++;
        if (c >= 2) {
          pairs++;
        }
        if (tile >= 27 || tile % 9 === 0 || tile % 9 === 8) {
          orphans++;
          if (c >= 2) {
            orphanPair = 1;
          }
        }
      }
      const sevenPairs = 6 - pairs + Math.max(0, 7 - kinds);
      const thirteenOrphans = 13 - orphans - orphanPair;
      return Math.min(sevenPairs, thirteenOrphans);
    }

    function shanten(counts) {
      return Math.min(standard(counts).missing - 1, specialShanten(counts));
    }

    function isImproving(std, tile) {
      if (tile < 27) {
        return (std.improvingLo & (1 << tile)) !== 0;
      }
      return (std.improvingHi & (1 << (tile - 27))) !== 0;
    }

    function analyze13(counts, visibleCounts) {
      const work = new Uint8Array(counts);
      const std = standard(work);
      const stdShanten = std.missing - 1;
      const curShanten = Math.min(stdShanten, specialShanten(work));
      const ukeireTiles = [];
      let ukeireCount = 0;

      for (let tile = 0; tile < TILE_TYPES; tile++) {
        const copies = COPIES - work[tile] - visibleCounts[tile];
        if (copies <= 0) {
          continue;
        }
        work[tile]++;
        const stdAfter = isImproving(std, tile) ? stdShanten - 1 : stdShanten;
        if (Math.min(stdAfter, specialShanten(work)) < curShanten) {
          ukeireCount += copies;
          ukeireTiles.push({ tile: tile, code: tileToCode(tile), remaining: copies });
        }
        work[tile]--;
      }

      return {
        hand: formatMPSZ(counts),
        shanten: curShanten,
        ukeire_count: ukeireCount,
        ukeire_tiles: ukeireTiles,
      };
    }

    function compareDiscards(a, b) {
      if (a.shanten !== b.shanten) {
        return a.shanten - b.shanten;
      }
      if (b.ukeire_count !== a.ukeire_count) {
        return b.ukeire_count - a.ukeire_count;
      }
      return b.ukeire_tiles.length - a.ukeire_tiles.length;
    }

    function analyze14(counts, visibleCounts) {
      const work = new Uint8Array(counts);
      const handShanten = shanten(work);
      const remaining = new Uint8Array(TILE_TYPES);
      for (let tile = 0; tile < TILE_TYPES; tile++) {
        // The discarded tile stays visible, so the original hand determines availability.
        remaining[tile] = COPIES - work[tile] - visibleCounts[tile];
      }

      const discards = [];
      for (let discard = 0; discard < TILE_TYPES; discard++) {
        if (work[discard] === 0) {
          continue;
        }
        work[discard]--;
        const std = standard(work);
        const stdShanten = std.missing - 1;
        const optShanten = Math.min(stdShanten, specialShanten(work));
        const ukeireTiles = [];
        let ukeireCount = 0;

        for (let tile = 0; tile < TILE_TYPES; tile++) {
          const copies = remaining[tile];
          if (copies === 0) {
            continue;
          }
          work[tile]++;
          const stdAfter = isImproving(std, tile) ? stdShanten - 1 : stdShanten;
          if (Math.min(stdAfter, specialShanten(work)) < optShanten) {
            ukeireCount += copies;
            ukeireTiles.push({ tile: tile, code: tileToCode(tile), remaining: copies });
          }
          work[tile]--;
        }

        work[discard]++;
        discards.push({
          discard: discard,
          discard_code: tileToCode(discard),
          shanten: optShanten,
          ukeire_count: ukeireCount,
          ukeire_tiles: ukeireTiles,
          best: false,
        });
      }

      // Stable sort preserving tile order on ties.
      discards.sort(function (a, b) {
        const cmp = compareDiscards(a, b);
        return cmp !== 0 ? cmp : a.discard - b.discard;
      });
      for (let i = 0; i < discards.length; i++) {
        discards[i].best = compareDiscards(discards[i], discards[0]) === 0;
      }

      return {
        hand: formatMPSZ(counts),
        shanten: handShanten,
        discards: discards,
      };
    }

    return {
      shanten: shanten,
      analyze13: analyze13,
      analyze14: analyze14,
      clear: function () {
        memo.clear();
      },
    };
  }

  function validateCombined(handCounts, visibleCounts) {
    for (let tile = 0; tile < TILE_TYPES; tile++) {
      if (handCounts[tile] + visibleCounts[tile] > COPIES) {
        throw new Error("hand and visible tiles exceed four copies of " + tileToCode(tile));
      }
    }
  }

  function calculateShanten(code) {
    const parsed = parseTiles(code);
    if (parsed.total !== HAND_SIZE - 1 && parsed.total !== HAND_SIZE) {
      throw new Error("expected 13 or 14 tiles, got " + parsed.total);
    }
    return createSolver().shanten(parsed.counts);
  }

  function analyzeHand(code, visibleCode) {
    const parsed = parseTiles(code);
    if (parsed.total !== HAND_SIZE) {
      throw new Error("discard analysis needs 14 tiles, got " + parsed.total);
    }
    const vis = parseTiles(visibleCode || "");
    validateCombined(parsed.counts, vis.counts);
    return createSolver().analyze14(parsed.counts, vis.counts);
  }

  function analyzeHandFlexible(code, visibleCode) {
    const parsed = parseTiles(code);
    const vis = parseTiles(visibleCode || "");
    validateCombined(parsed.counts, vis.counts);
    if (parsed.total === HAND_SIZE - 1) {
      const res = createSolver().analyze13(parsed.counts, vis.counts);
      res.mode = 13;
      return res;
    }
    if (parsed.total === HAND_SIZE) {
      const res = createSolver().analyze14(parsed.counts, vis.counts);
      res.mode = 14;
      return res;
    }
    throw new Error("expected 13 or 14 tiles, got " + parsed.total);
  }

  // Deterministic PRNG (Mulberry32) for reproducible offline drills.
  function mulberry32(seed) {
    let a = seed >>> 0;
    return function () {
      a = (a + 0x6d2b79f5) | 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  // Build standard 136-tile Riichi wall (with 1 red five per numbered suit when redFives=true).
  function buildWall(redFives) {
    const wall = [];
    for (let tile = 0; tile < TILE_TYPES; tile++) {
      const baseCode = tileToCode(tile);
      const isFive = tile === 4 || tile === 13 || tile === 22;
      for (let copy = 0; copy < COPIES; copy++) {
        if (redFives && isFive && copy === 0) {
          wall.push("0" + baseCode[1]);
        } else {
          wall.push(baseCode);
        }
      }
    }
    return wall;
  }

  function generateDrill(seed, redFives) {
    const rng = mulberry32(seed === undefined ? 1651 : seed);
    const solver = createSolver();
    const useRed = redFives !== false;

    for (let attempt = 0; attempt < 64; attempt++) {
      const wall = buildWall(useRed);
      const drawn = [];
      const counts = new Uint8Array(TILE_TYPES);
      for (let i = 0; i < HAND_SIZE; i++) {
        const j = i + Math.floor(rng() * (wall.length - i));
        const tmp = wall[i];
        wall[i] = wall[j];
        wall[j] = tmp;
        drawn.push(wall[i]);
        counts[codeToTile(wall[i])]++;
      }
      // Draw a Dora indicator from the remaining dead wall.
      const doraIdx = HAND_SIZE + Math.floor(rng() * (wall.length - HAND_SIZE));
      const doraIndicator = wall[doraIdx];

      solver.clear();
      const sh = solver.shanten(counts);
      if (sh < 1 || sh > 3) {
        continue;
      }
      const visCounts = new Uint8Array(TILE_TYPES);
      visCounts[codeToTile(doraIndicator)] = 1;
      const analysis = solver.analyze14(counts, visCounts);
      if (analysis.discards.length > 1 && !analysis.discards[analysis.discards.length - 1].best) {
        // Keep the first 13 sorted and the 14th as the tsumo tile.
        const tsumo = drawn[HAND_SIZE - 1];
        const sortedMain = sortTokens(drawn.slice(0, HAND_SIZE - 1));
        return {
          seed: seed,
          tokens: sortedMain.concat([tsumo]),
          doraIndicator: doraIndicator,
          visibleTokens: [doraIndicator],
          analysis: analysis,
        };
      }
    }
    throw new Error("could not generate a Mahjong drill in 64 attempts");
  }

  function doraFromIndicator(indicatorToken) {
    const tile = codeToTile(indicatorToken);
    if (tile < 27) {
      const suit = Math.floor(tile / 9);
      const rank = tile % 9;
      return tileToCode(suit * 9 + ((rank + 1) % 9));
    }
    // Winds: 1z->2z->3z->4z->1z; Dragons: 5z->6z->7z->5z
    if (tile <= 30) {
      return tileToCode(27 + ((tile - 27 + 1) % 4));
    }
    return tileToCode(31 + ((tile - 31 + 1) % 3));
  }

  const api = {
    TILE_TYPES: TILE_TYPES,
    COPIES: COPIES,
    HAND_SIZE: HAND_SIZE,
    tileToCode: tileToCode,
    codeToTile: codeToTile,
    isRedToken: isRedToken,
    parseTiles: parseTiles,
    formatMPSZ: formatMPSZ,
    formatTokensMPSZ: formatTokensMPSZ,
    sortTokens: sortTokens,
    calculateShanten: calculateShanten,
    analyzeHand: analyzeHand,
    analyzeHandFlexible: analyzeHandFlexible,
    generateDrill: generateDrill,
    doraFromIndicator: doraFromIndicator,
  };

  if (typeof module !== "undefined" && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.MahjongSolver = api;
  }
})(typeof globalThis !== "undefined" ? globalThis : this);
