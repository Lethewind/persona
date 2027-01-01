// @vitest-environment node
// The build's React as ES modules (react-modules.ts), which keeps the first screen's files small.
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { build } from "vite";
import { expect, it, vi } from "vitest";
import { reactModules } from "../react-modules";

const WEB = fileURLToPath(new URL("..", import.meta.url));
const ENTRY = `
  import * as React from "react";
  import cjs, { useState } from "react";
  import { jsx, jsxs, Fragment } from "react/jsx-runtime";
  import { renderToStaticMarkup } from "react-dom/server.browser";
  const Count = () => { const [n] = useState(2); return jsxs(Fragment, { children: [jsx("b", { children: n }), jsx("i", {})] }); };
  export const html = renderToStaticMarkup(jsx(Count, {}));
  export const missing = Object.keys(cjs).filter((name) => React[name] !== cjs[name]);
`;

it("builds React as ES modules with plain calls, every export and one React", async () => {
  vi.stubEnv("NODE_ENV", "production"); // the React the build ships; the plugin read its names from the development one
  const out = await build({
    configFile: false, root: WEB, logLevel: "silent", publicDir: false,
    plugins: [reactModules, { name: "entry", enforce: "pre", resolveId: (id) => (id === "entry" ? "\0entry" : null), load: (id) => (id === "\0entry" ? ENTRY : null) }],
    build: { write: false, minify: false, rolldownOptions: { input: "entry", preserveEntrySignatures: "strict", output: { codeSplitting: false } } },
  });
  const [chunk] = (out as { output: { code: string }[] }).output;
  expect(chunk.code).not.toMatch(/\(0, ?[\w$.]+\.(useState|jsxs?)\)/);
  const page = await import(/* @vite-ignore */ `data:text/javascript,${encodeURIComponent(chunk.code)}`) as { html: string; missing: string[] };
  expect(page).toMatchObject({ html: "<b>2</b><i></i>", missing: [] }); // a hook of a second React would throw
});

it("is in the app's own build", () => {
  expect(readFileSync(new URL("../vite.config.ts", import.meta.url), "utf8")).toMatch(/plugins: \[coreOnly\(\), reactModules\b/);
});
