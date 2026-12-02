export const DEFAULT_LIVE_THROTTLE_MS = 600;
export const DEFAULT_LIVE_HEARTBEAT_MS = 5000;

export function estimateChunkTokens(text) {
  if (typeof text !== "string" || !text) return 0;
  let total = 0;
  for (let i = 0; i < text.length; i++) {
    const c = text.charCodeAt(i);
    if (c >= 0xd800 && c <= 0xdbff && i + 1 < text.length) {
      const next = text.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        total += 1;
        i++;
        continue;
      }
    }
    if (
      (c >= 0x3000 && c <= 0x30ff) ||
      (c >= 0x3400 && c <= 0x4dbf) ||
      (c >= 0x4e00 && c <= 0x9fff) ||
      (c >= 0xac00 && c <= 0xd7af) ||
      (c >= 0xf900 && c <= 0xfaff) ||
      (c >= 0xff00 && c <= 0xffef)
    ) {
      total += 0.85;
    } else if (c === 0x0a || c === 0x0d) {
      total += 0.5;
    } else if (c === 0x20 || c === 0x09) {
      total += 0.15;
    } else if (
      (c >= 0x30 && c <= 0x39) ||
      (c >= 0x41 && c <= 0x5a) ||
      (c >= 0x61 && c <= 0x7a)
    ) {
      total += 0.25;
    } else if (c < 0x80) {
      total += 0.45;
    } else {
      total += 0.6;
    }
  }
  return total;
}

export function turnOutputTokensFromSteps(steps, baseMax = -1) {
  if (!Array.isArray(steps) || !steps.length) return 0;
  let total = 0;
  for (let i = 0; i < steps.length; i++) {
    const step = steps[i];
    if (!step || step.type !== "PLANNER_RESPONSE") continue;
    const idx = Number.isInteger(step.step_index) ? step.step_index : i;
    if (idx <= baseMax) continue;
    const out = Number(step.output_tokens ?? step.usage?.output_tokens ?? 0);
    if (Number.isFinite(out) && out > 0) total += Math.floor(out);
  }
  return total;
}

export function createTurnLiveTracker({
  startedAtMs = Date.now(),
  throttleMs = DEFAULT_LIVE_THROTTLE_MS,
  heartbeatMs = DEFAULT_LIVE_HEARTBEAT_MS,
  now = Date.now,
  isWatching = () => true,
  onEmit = () => false,
} = {}) {
  let estFloat = 0;
  let calibratedTotal = 0;
  let tokensDown = 0;
  let thinking = false;
  let paused = false;
  let verb = "";
  let hasActivity = false;
  let hasEmitted = false;
  let closed = false;
  let lastEmitMs = -Infinity;
  let lastEmitAtIso = "";
  let emitTimer;
  let heartbeatTimer;
  const activeTools = new Set();

  function clearTimers() {
    if (emitTimer) {
      clearTimeout(emitTimer);
      emitTimer = undefined;
    }
    if (heartbeatTimer) {
      clearTimeout(heartbeatTimer);
      heartbeatTimer = undefined;
    }
  }

  function scheduleHeartbeat() {
    if (heartbeatTimer) {
      clearTimeout(heartbeatTimer);
      heartbeatTimer = undefined;
    }
    if (closed || !paused || !hasEmitted || !(heartbeatMs > 0) || !isWatching()) return;
    heartbeatTimer = setTimeout(() => {
      heartbeatTimer = undefined;
      if (closed || !paused || !isWatching()) return;
      emitNow({ reuseAt: false });
    }, heartbeatMs);
    heartbeatTimer.unref?.();
  }

  function buildPayload(tNow, reuseAt) {
    const elapsedS = Math.max(0, Math.floor((tNow - startedAtMs) / 1000));
    const at = reuseAt && lastEmitAtIso ? lastEmitAtIso : new Date(tNow).toISOString();
    const payload = { at };
    if (verb) payload.verb = verb;
    if (elapsedS > 0) payload.elapsed_s = elapsedS;
    if (tokensDown > 0) payload.tokens_down = tokensDown;
    if (thinking) payload.thinking = true;
    if (paused) payload.paused = true;
    return payload;
  }

  function emitNow({ reuseAt = false } = {}) {
    if (closed || !hasActivity) return false;
    if (emitTimer) {
      clearTimeout(emitTimer);
      emitTimer = undefined;
    }
    if (!isWatching()) {
      if (heartbeatTimer) {
        clearTimeout(heartbeatTimer);
        heartbeatTimer = undefined;
      }
      return false;
    }
    const tNow = now();
    const payload = buildPayload(tNow, reuseAt);
    const sent = onEmit(payload) !== false;
    if (sent) {
      hasEmitted = true;
      lastEmitMs = tNow;
      lastEmitAtIso = payload.at;
    }
    if (paused) scheduleHeartbeat();
    else if (heartbeatTimer) {
      clearTimeout(heartbeatTimer);
      heartbeatTimer = undefined;
    }
    return sent;
  }

  function scheduleEmit() {
    if (closed || !hasActivity || !isWatching()) return;
    const wait = Math.max(0, lastEmitMs + throttleMs - now());
    if (wait === 0) {
      emitNow();
      return;
    }
    if (emitTimer) return;
    emitTimer = setTimeout(() => {
      emitTimer = undefined;
      emitNow();
    }, wait);
    emitTimer.unref?.();
  }

  return {
    get closed() {
      return closed;
    },
    get tokensDown() {
      return tokensDown;
    },
    get paused() {
      return paused;
    },
    get thinking() {
      return thinking;
    },
    onChunk(kind, text) {
      if (closed || typeof text !== "string" || !text) return;
      hasActivity = true;
      const wasPaused = paused;
      const nextThinking = kind === "thought";
      const phaseChanged = wasPaused || thinking !== nextThinking || !hasEmitted;
      activeTools.clear();
      paused = false;
      thinking = nextThinking;
      verb = nextThinking ? "Thinking" : "Generating";
      estFloat += estimateChunkTokens(text);
      const nextTokens = Math.max(tokensDown, calibratedTotal, Math.floor(estFloat));
      const becamePositive = tokensDown === 0 && nextTokens > 0;
      tokensDown = nextTokens;
      if (phaseChanged || becamePositive) emitNow();
      else scheduleEmit();
    },
    onToolStart(toolCallId) {
      if (closed) return;
      hasActivity = true;
      activeTools.add(toolCallId || "__tool__");
      const changed = !paused || thinking || verb !== "Working";
      paused = true;
      thinking = false;
      verb = "Working";
      if (changed) emitNow();
    },
    onToolEnd(toolCallId) {
      if (closed) return;
      if (toolCallId) activeTools.delete(toolCallId);
      else activeTools.clear();
    },
    calibrate(realTotal) {
      if (closed || !Number.isFinite(realTotal) || realTotal <= 0) return false;
      const total = Math.floor(realTotal);
      if (total <= calibratedTotal) return false;
      calibratedTotal = total;
      if (total > estFloat) estFloat = total;
      if (total <= tokensDown) return false;
      hasActivity = true;
      tokensDown = total;
      if (!verb) verb = paused ? "Working" : thinking ? "Thinking" : "Generating";
      // Reuse lastEmitAtIso so token-rate.ts applies the correction with gap <= 0 (zero TPS spike).
      emitNow({ reuseAt: Boolean(lastEmitAtIso) });
      return true;
    },
    syncWatch() {
      if (closed || !hasActivity) return false;
      return emitNow();
    },
    end() {
      if (closed) return;
      closed = true;
      clearTimers();
      if (hasEmitted) {
        hasEmitted = false;
        onEmit(null);
      }
    },
  };
}
