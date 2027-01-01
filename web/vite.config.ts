/// <reference types="vitest/config" />
import { createHash } from "node:crypto";
import { rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { defineConfig, minify, normalizePath, type Logger, type Plugin } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { afterPaintFiles, brotliCopies, chatSlotModules, earlyCatalogBytes, EARLY_CATALOG_BUDGET, firstScreenBytes, firstScreenOverBudget, firstScreenRoom, fontStartupScript, gzipBytes, IDLE_TIER_BUDGET, idleImports, bootFiles, localeDirs, preloadAfterBase, preloadScript, standalonePages, STARTUP_AFTER_PAINT, startupGaps, startupSurplus, stylesheetScript, type PreloadFiles } from "./src/startup-preload";
import { codeSplitting } from "./src/chunk-groups";
import { preloadLists } from "./src/preload-lists";
import { firstScreenCss, FRAMES } from "./src/first-screen-css";
import { textScale } from "./src/lib/text-scale";
import { hasSelectors } from "./src/lib/has-selectors";
import { classicWorkerProblem } from "./src/sw-entry-check";
import { afterPaintTag, bootTag } from "./src/lib/sw-routes";
import { clientKeys, earlyEntries, i18nCatalogs, i18nTestCatalogs, moduleIds, namespaceModule, startupEntries } from "./i18n-catalogs";
import { earlyEntryIds, holdLazyImports } from "./hold-lazy-imports";
import { pageTokensPlugin } from "./page-tokens";
import { reactModules } from "./react-modules";
import { thirdPartyLicenses } from "./third-party-licenses";
import { compatBootstrap } from "./compat-bootstrap";
import { testCompileCacheEnv, testWorkerLimit } from "./test-scheduling";
import { CORE_ONLY, coreOnly } from "./core-only";
import { configDefaults } from "vitest/config";
import { browserExtensionAsset } from "./scripts/browser-extension-zip";
import { sourceOffsets } from "./source-offsets";

// `npm run dev` talks to a hub through Vite's proxy: PERSONA_HUB_URL (eval "$(python3 ../scripts/persona_config.py env)").
const environment = (globalThis as { process?: { env: Record<string, string | undefined> } }).process?.env ?? {};
const hub = environment.PERSONA_HUB_URL || "http://127.0.0.1:18660";

// The hub admin UI (docs/operations/admin.md) is its own page, admin/index.html. Its code goes under admin/assets/, which the hub
// serves only to sources inside admin.access; the client's bundle never references it.
// The admin UI's strings (src/i18n/locales/<lang>/admin.ts and its admin-*.json) are admin code too.
const adminStrings = /\/src\/i18n\/locales\/[^/]+\/(?:admin-[\w-]+\.json|_meta\.json\?catalog=admin)$/;
const adminOnly = (ids: string[]) =>
  ids.length > 0 && ids.every((id) => id.includes("/src/admin/") || id.endsWith("/admin/index.html") || (adminStrings.test(id) || id.startsWith("\0i18n-catalog:admin:")));

const markdownParser = /\/node_modules\/(?:react-markdown|unified|remark-[^/]+|micromark[^/]*|mdast-[^/]+|hast-[^/]+)\/|\/src\/(?:ui\/(?:Markdown|stream\/Chunk|markdown-compile)\.tsx?|ui\/markdown\.worker\.ts|views\/extensions\/ViewMarkdown\.tsx)$/;

// Dev only: /admin and its client-side routes get admin/index.html (Vite's own fallback is the root index.html).
const adminFallback: Plugin = {
  name: "admin-fallback",
  apply: "serve",
  configureServer(server) {
    server.middlewares.use((req, _res, next) => {
      const r = req as unknown as { url?: string };
      const [path, query] = (r.url ?? "").split(/\?(.*)/s);
      if ((path === "/admin" || path.startsWith("/admin/")) && !path.split("/").pop()!.includes(".")) {
        r.url = "/admin/index.html" + (query ? `?${query}` : "");
      }
      next();
    });
  },
};

// Dev only: the component showcase's pictures (showcase.html, #829). The hub serves an extension's own picture (a ref) at
// /api/v1/extensions/<id>/-/image/<token>; the showcase's fake hub writes "dev-showcase.<ref>" as the token (a real one
// never starts so), and this serves the file of that name from src/showcase/images (anything else goes on to the hub).
const showcaseImages: Plugin = {
  name: "showcase-images",
  apply: "serve",
  configureServer(server) {
    const dir = fileURLToPath(new URL("./src/showcase/images/", import.meta.url));
    server.middlewares.use(async (req, res, next) => {
      const m = /^\/api\/v1\/extensions\/showcase\/-\/image\/dev-showcase\.([A-Za-z0-9_.-]+)(?:\?|$)/.exec(req.url ?? "");
      if (!m || m[1].includes("..")) return next();
      const { readFile } = await import("node:fs/promises");
      try {
        const body = await readFile(dir + m[1] + ".png");
        res.setHeader("Content-Type", "image/png");
        res.setHeader("X-Content-Type-Options", "nosniff");
        res.end(body);
      } catch {
        res.statusCode = 404;
        res.end();
      }
    });
  },
};

// Start the React shell and fetch the catalog and workspace concurrently. A modulepreload
// fetches and parses without evaluation (App still runs only after
// the catalog is set). The catalog is the preferred language's, picked like i18n/index.ts preferredLanguage (the
// script is src/startup-preload.ts, tested against it); a module's page of its own (core/module-host.ts
// `standalonePages`, the live screen's /screen/<machine>) never loads App, so it gets the catalog and its standalone.tsx.
//
// The preloaded catalog is client-startup (web/i18n-catalogs.ts). Check key literals in the startup chunks and in
// the static closure of the lazy entries allowed to run with client-early.
//
// The preload files, main and its static imports, the early entry chunks, and the later catalog tiers get brotli
// copies (name.br, src/startup-preload.ts brotliCopies), which the hub sends as stored to a browser that takes br
// (docs/web/web.md "Precompressed assets"). The build then fails if any language's first screen sends more than
// FIRST_SCREEN_BUDGET, counted with the hashes of the files it names and the minified names its files import from
// each other as fixed strings (src/startup-preload.ts firstScreenBytes). Under it, the build prints each language's
// count and the room left (firstScreenRoom), a warning when that is under FIRST_SCREEN_LOW_ROOM.
//
// After start the page also fetches, once the browser is idle, the chunks of each lazyPage(…, { idle: true }) and
// what they import beyond those files (src/lib/lazy-page.ts): the build fails if they send more than IDLE_TIER_BUDGET.
function startupPreload(idle: Set<string>): Plugin {
  let enforceBudgets = true;
  let building = false;
  const appHTML = normalizePath(fileURLToPath(new URL("./index.html", import.meta.url)));
  // The inline scripts are classic scripts, so their top-level names stay as written (Oxc mangles only within them).
  const compact = async (script: string) => {
    const out = await minify("startup-inline.js", script, { compress: { target: "es2022" } });
    if (out.errors.length) throw new Error(`startup-preload: minifying an inline script: ${out.errors.map((e) => e.message).join("; ")}`);
    return out.code.trim();
  };
  let startup: string[] | undefined; // the first screen's files, set by transformIndexHtml for the client page
  let screens: [string, string[]][] = []; // each language's first screen of the App (not the live screen)
  let earlyFiles: string[] = []; // the main conversation's early entry chunks and their static dependencies, set by transformIndexHtml
  let coalescedFiles: string[] = []; // post-paint coalesced chunks (chat-rare) that also get .br copies
  let earlyCatalogs: [string, string][] = [];
  let idleFiles: string[] = []; // their files beyond the first screen's, set by transformIndexHtml
  // Lazy chunks `/` loads right after its first render (views/after-paint.tsx, startup lazy entries, and chat-slot
  // feature modules): the service worker keeps them with the shell (src/lib/sw-routes.ts afterPaintTag) so a kept
  // shell opens `/` offline or with static assets unreachable (#48635).
  const afterPaint = new Set<string>();
  const chatSlotCode = new Set<string>();
  let partCss: { file: string; whole: string; css: string } | undefined; // the first screen's part of the stylesheet
  let logger: Logger | undefined;
  return {
    name: "startup-preload",
    configResolved(config) {
      building = config.command === "build";
      enforceBudgets = config.mode !== "development-update";
      logger = config.logger;
    },
    async transform(code, id) {
      if (!building || !id.includes("/src/") || !code.includes("lazyPage(")) return;
      let specs: string[];
      try {
        specs = idleImports(code);
      } catch (e) {
        this.error(`startup-preload: ${(e as Error).message}`); // Rollup names the file
      }
      for (const spec of specs) {
        const target = await this.resolve(spec, id);
        if (!target) this.error(`startup-preload: ${id} loads ${spec} at idle, which does not resolve`);
        idle.add(target.id);
      }
    },
    buildEnd(error) {
      if (!building || error) return;
      // read from the module graph, so it holds however the imports are written, and anew on every build
      afterPaint.clear();
      chatSlotCode.clear();
      const slotDescriptors = CORE_ONLY ? [] : chatSlotModules().map((id) => `/src/modules/${id}/module.ts`);
      for (const id of this.getModuleIds()) {
        if (id.endsWith(AFTER_PAINT)) {
          for (const target of this.getModuleInfo(id)?.dynamicallyImportedIds ?? []) afterPaint.add(target);
        }
        if (slotDescriptors.some((suffix) => id.endsWith(suffix))) {
          for (const target of this.getModuleInfo(id)?.dynamicallyImportedIds ?? []) {
            afterPaint.add(target);
            if (!target.startsWith("\0i18n-catalog:")) chatSlotCode.add(target);
          }
        }
      }
      if (slotDescriptors.length) {
        afterPaint.add(MODULE_CODE);
        chatSlotCode.add(MODULE_CODE);
      }
      for (const id of STARTUP_AFTER_PAINT_IDS) afterPaint.add(id);
      for (const id of earlyEntryIds) {
        if (!this.getModuleInfo(id)?.dynamicImporters.length) {
          this.error(`startup-preload: ${id} is no longer a lazy entry; remove it from src/i18n/early-entries.json`);
        }
      }
    },
    // Each lazy import names the stylesheets of all it needs, the page's own among them. The page links only a part of
    // that one, so Vite's loader would add the whole one after the lazy pages' stylesheets, and the early entries would
    // wait for it. Its place in those lists goes to the script beside it, which is always loaded already.
    generateBundle: {
      order: "post",
      handler(_, bundle) {
        if (!partCss) return;
        const name = partCss.whole.slice(partCss.whole.lastIndexOf("/") + 1);
        const script = Object.values(bundle).find((f) => f.type === "chunk" && f.viteMetadata?.importedCss.has(partCss!.whole));
        if (!script) this.error(`startup-preload: no script comes with ${partCss.whole}`);
        for (const chunk of Object.values(bundle)) {
          if (chunk.type === "chunk" && chunk.code.includes(name)) chunk.code = chunk.code.replaceAll(name, script.fileName.slice(script.fileName.lastIndexOf("/") + 1));
        }
      },
    },
    async writeBundle({ dir }, bundle) {
      if (!startup) this.error("startup-preload: index.html was not transformed, so the first screen's files are unknown");
      // Vite copies public/ verbatim. Keep the local build cache out of the deployed client.
      await rm(join(dir!, "pake/.pake-build-stamp.json"), { force: true });
      // Development updates still validate modules and resources, but skip release compression and budgets.
      if (partCss) await writeFile(join(dir!, partCss.file), partCss.css);
      if (!enforceBudgets) return;
      await brotliCopies(dir!, [...new Set([...startup, ...earlyFiles, ...coalescedFiles])]);
      const bytes = await firstScreenBytes(dir!, screens, [...Object.keys(bundle), ...(partCss ? [partCss.file] : [])]);
      const overBudget = firstScreenOverBudget(bytes);
      if (overBudget) this.error(overBudget);
      const room = firstScreenRoom(bytes);
      if (room.low) logger?.warn(room.line);
      else logger?.info(room.line);
      const earlyBytes = await earlyCatalogBytes(dir!, earlyCatalogs);
      const sizes = earlyBytes.map(([lang, size]) => `${lang} ${size.toLocaleString("en-US")} B`).join(", ");
      const earlyLine = `startup-preload: client-early ${sizes}; EARLY_CATALOG_BUDGET ${EARLY_CATALOG_BUDGET.toLocaleString("en-US")} B per language`;
      if (earlyBytes.some(([, size]) => size > EARLY_CATALOG_BUDGET)) this.error(`${earlyLine} exceeded`);
      logger?.info(earlyLine);
      const idleBytes = await gzipBytes(dir!, idleFiles);
      if (idleBytes > IDLE_TIER_BUDGET) {
        this.error(`startup-preload: the pages loaded at idle send ${idleBytes} B, over their budget of ${IDLE_TIER_BUDGET} B (src/startup-preload.ts IDLE_TIER_BUDGET): load one on intent (lazyPage routes) instead`);
      }
      logger?.info(`startup-preload: idle tier ${idleBytes.toLocaleString("en-US")} B; ${(IDLE_TIER_BUDGET - idleBytes).toLocaleString("en-US")} B left under IDLE_TIER_BUDGET`);
    },
    transformIndexHtml: {
      order: "post",
      async handler(html, ctx) {
        const fontTag = (script: string) => ({ tag: "script", children: script, injectTo: "body" as const });
        if (!ctx.bundle) {
          if (normalizePath(ctx.filename) !== appHTML) return html;
          const url = new URL(ctx.originalUrl ?? ctx.path, "http://localhost");
          if (url.pathname === "/" && url.searchParams.getAll("safe_ui").includes("1")) {
            return html.replace(/<script type="module"[^>]*src="[^"]*main.tsx"><\/script>/, "");
          }
          return [fontTag(fontStartupScript("src/ui/font-startup.ts"))];
        }
        if (ctx.chunk?.name !== "main") return html; // not admin/index.html
        const chunks = Object.values(ctx.bundle).filter((c) => c.type === "chunk");
        // react-dom/client shares a chunk with other modules (no facade): look a module up by the chunk holding it.
        const byModule = (path: string) => chunks.find((c) => c.moduleIds.some((id) => id.endsWith(path)));
        const find = (path: string) => {
          const chunk = byModule(path);
          if (!chunk) throw new Error(`startup-preload: no chunk holds ${path}`);
          return chunk;
        };
        // Each group: the chunks of its roots and everything they import statically, the JS and the CSS, minus the
        // files the page already loads (main and its static imports have their tags; a page group skips the shared one).
        const group = (roots: (typeof chunks)[number][], loaded: Set<string>) => {
          const files: string[] = [];
          const visit = (chunk: (typeof chunks)[number]) => {
            if (loaded.has(chunk.fileName)) return;
            loaded.add(chunk.fileName);
            files.push(chunk.fileName, ...(chunk.viteMetadata?.importedCss ?? []));
            for (const name of chunk.imports) visit(chunks.find((c) => c.fileName === name)!);
          };
          roots.forEach(visit);
          return files;
        };
        const langs = localeDirs(fileURLToPath(new URL("./src/i18n/locales", import.meta.url)));
        const meta = (lang: string) => fileURLToPath(new URL(`./src/i18n/locales/${lang}/_meta.json`, import.meta.url));
        const catalogs = (kind: string) => Object.fromEntries(Object.keys(langs).map((lang) => [lang, find(`i18n-catalog:${kind}:${meta(lang)}.js`).fileName]));
        const main = new Set([ctx.chunk.fileName, ...ctx.chunk.imports]);
        // main, what it imports statically and their CSS: the page's own tags (Vite preloads the whole static closure)
        const entry = group([ctx.chunk], new Set());
        const shared = group([find("/react-dom/client.js")], main);
        const page = (roots: string[]) => group(roots.map(find), new Set([...main, ...shared]));
        const files: PreloadFiles = {
          entry: entry.filter((file) => file.endsWith(".js")),
          shared,
          app: page(["/src/ui/extension-theme-provider.tsx", "/src/App.tsx"]),
          // the modules with such pages, which main.tsx reads first, then the page's own code; the core-only lane builds
          // no module, so it has none of their pages
          standalone: Object.fromEntries((CORE_ONLY ? [] : standalonePages()).map(({ base, module }) => [base, { module, files: page(["/src/modules/standalone.ts", `/src/modules/${module}/standalone.tsx`]) }])),
          catalogs: catalogs("client-startup"),
          matches: Object.fromEntries(Object.entries(langs).flatMap(([lang, ms]) => ms.map((m) => [m.toLowerCase(), lang]))),
        };
        // What runs with only the startup catalog: the groups and main.tsx's other imports (not preloaded).
        const own = Object.values(files.standalone).flatMap((p) => p.files);
        const first = new Set([...entry, ...shared, ...files.app, ...own, ...group(["/src/lib/back-close.ts", "/src/lib/error-reports-start.ts"].map(find), new Set())]);
        const fonts = find("/src/ui/font-startup.ts");
        if (first.has(fonts.fileName)) this.error("startup-preload: web fonts must load after the first screen");
        // a module's own strings load with its code (core/module-host.ts loadModule), before a page of its own draws
        const modules = moduleIds(meta("en"));
        const keys = clientKeys(meta("en")).filter((key) => !namespaceModule(key.slice(0, key.indexOf(".")), modules));
        const startupKeys = startupEntries(meta("en"));
        const firstCode = chunks.filter((c) => first.has(c.fileName)).map((c) => c.code);
        const gaps = startupGaps(firstCode, keys, startupKeys);
        // the other way (#23435): entries whose words the first screen carries though none of its code can read them
        const surplus = startupSurplus(firstCode, keys, startupKeys);
        if (surplus.length) {
          logger?.warn(`startup-preload: src/i18n/startup-namespaces.json lists ${surplus.length} entries the first screen's code cannot read (their words could load after startup): ${surplus.join(", ")}`);
        }
        if (gaps.length) {
          throw new Error(`startup-preload: the first screen's code names ${gaps.join(", ")}, which the page reads before the rest of the catalog is in: add them to src/i18n/startup-namespaces.json (a key there takes every key that begins with it, a namespace all of it; list a namespace whole only when the first screen reads most of it), and take out its "!" entry if it has one`);
        }
        const early = new Set(group([...earlyEntryIds].map(find), new Set(first)));
        earlyFiles = [...early];
        const chatSlotFiles = new Set(afterPaintFiles(chatSlotCode, chunks, first));
        const earlyGaps = startupGaps(
          chunks.filter((c) => early.has(c.fileName) || chatSlotFiles.has(c.fileName)).map((c) => c.code),
          keys,
          [...startupKeys, ...earlyEntries(meta("en"))],
        );
        if (earlyGaps.length) {
          throw new Error(`startup-preload: the main conversation's early entries read ${earlyGaps.join(", ")} before the rest of the catalog is in: add them to src/i18n/early-namespaces.json (a key there takes every key that begins with it, a namespace all of it)`);
        }
        const earlyCatalogFiles = catalogs("client-early");
        earlyCatalogs = Object.entries(earlyCatalogFiles);
        startup = [...new Set([...entry, ...shared, ...files.app, ...own, ...Object.values(files.catalogs), ...Object.values(earlyCatalogFiles), ...Object.values(catalogs("client-rest"))])];
        if (!idle.size) throw new Error("startup-preload: no lazyPage(…, { idle: true }) was found, so the idle tier's budget would check nothing");
        idleFiles = group([...idle].map(find), new Set([...first, ...startup]));
        const idleSet = new Set(idleFiles);
        for (const chunk of chunks) {
          const tier = first.has(chunk.fileName) ? "first screen" : idleSet.has(chunk.fileName) ? "idle tier" : undefined;
          const parser = tier && chunk.moduleIds.find((id) => markdownParser.test(id));
          if (parser) this.error(`startup-preload: Markdown parser ${parser} is in the ${tier} (${chunk.fileName}); load it on demand`);
        }
        screens = Object.entries(files.catalogs).map(([lang, catalog]) => [lang, [...new Set([...entry, ...shared, ...files.app, catalog])]]);
        // The main conversation links only the first screen's part of the page's stylesheet; the whole one takes its place
        // after the first messages (src/first-screen-css.ts, src/lib/rest-styles.ts). Other addresses link the whole one. What runs before that: the first screen, the early
        // entries, main.tsx's own lazy imports and the Markdown worker, whose HTML carries classes of its own.
        const [whole, ...others] = entry.filter((file) => file.endsWith(".css"));
        const sheet = whole === undefined ? undefined : ctx.bundle[whole];
        if (sheet?.type !== "asset" || others.length) throw new Error(`startup-preload: expected one stylesheet for the page, found ${[whole, ...others].filter(Boolean).join(", ") || "none"}`);
        const direct = group(ctx.chunk.dynamicImports.flatMap((file) => chunks.find((c) => c.fileName === file) ?? []), new Set());
        const before = new Set([...first, ...early, ...direct]);
        const frames = FRAMES.map((file) => {
          const id = normalizePath(fileURLToPath(new URL(`./src/${file}`, import.meta.url)));
          const code = chunks.map((c) => c.modules[id]?.code).find(Boolean);
          if (!code) throw new Error(`startup-preload: ${id} is not in the bundle, so the classes it draws with are unknown`);
          return code;
        });
        const worker = Object.values(ctx.bundle).filter((f) => f.fileName.includes("markdown.worker"));
        if (!worker.length) throw new Error("startup-preload: the Markdown worker is not in the bundle, so the classes of its HTML are unknown");
        const css = firstScreenCss(String(sheet.source), [html, ...frames, ...chunks.filter((c) => before.has(c.fileName)).map((c) => c.code), ...worker.map((f) => (f.type === "chunk" ? f.code : String(f.source)))].join("\n"));
        const file = `assets/first-screen-${createHash("sha256").update(css).digest("hex").slice(0, 8)}.css`;
        const link = `<link rel="stylesheet" crossorigin href="./${whole}">`;
        if (html.split(link).length !== 2) throw new Error(`startup-preload: index.html does not link ${whole} once, as ${link}`);
        // Keep literal tags for shell fingerprinting and offline verification, but inert for recovery.
        // Activate after the HTML skeleton, before linking CSS so a stalled stylesheet cannot hide it.
        const tags: string[] = [];
        html = html.replace(/<script type="module"[^>]* src="[^"]+"><\/script>|<link rel="modulepreload"[^>]*>/g, (tag) => {
          tags.push(tag);
          return "";
        });
        if (!tags.some((tag) => tag.includes(ctx.chunk!.fileName))) this.error("startup-preload: missing module entry");
        html = html.replace(link, "").replace("</body>", () => `<template id="boot-assets">${tags.join("")}</template>
    <script>
      if (!window.__personaRecovery) {
        document.head.appendChild(document.importNode(document.getElementById("boot-assets").content, true));
      }
    </script>
    <script>${stylesheetScript({ part: file, whole })}</script>
  </body>`);
        files.sheet = { part: file, whole };
        partCss = { file, whole, css };
        screens = screens.map(([lang, files]) => [lang, files.map((f) => (f === whole ? file : f))]);
        startup = [...startup, file];
        // Keep the shell small as the deferred startup adds an inline loader. Compile the adjacent before-paint
        // scripts too, since the HTML entry's classic scripts do not go through the normal JS minifier.
        for (const [tag, source] of html.matchAll(/<script>([\s\S]*?)<\/script>/g)) {
          html = html.replace(tag, `<script>${await compact(source)}</script>`);
        }
        coalescedFiles = chunks
          .filter((c) => c.name === "chat-early" || c.name === "chat-rare")
          .map((c) => c.fileName)
          .sort();
        const postPaintChunks = chunks
          .filter((c) => c.name === "chat-early")
          .map((c) => c.fileName)
          .sort();
        // what the page loads before it draws beyond the files named above: the service worker keeps them with the shell,
        // which cannot start offline without them
        const boot = bootFiles(ctx.chunk, chunks, new Set([...entry, ...shared, ...files.app]), Object.values(earlyCatalogFiles));
        if (boot.length) html = html.replace("</head>", () => `${bootTag(boot)}</head>`);
        const cachedUpFront = new Set([...entry, ...shared, ...files.app, ...own, ...Object.values(files.catalogs), ...Object.values(earlyCatalogFiles), file, ...boot]);
        const later = afterPaintFiles(afterPaint, chunks, cachedUpFront);
        if (later.length) html = html.replace("</head>", () => `${afterPaintTag(later)}</head>`);
        return {
          html: preloadAfterBase(html, await compact(preloadScript(files, { earlyAssistant: true }))),
          tags: [fontTag(await compact(fontStartupScript(fonts.fileName, postPaintChunks)))],
        };
      },
    },
  };
}

// Build only: when this build was made, in .build.json beside index.html (SOURCE_DATE_EPOCH when set, for a
// reproducible build). The hub reads it to tell whether its data dir's copy is older than the one built into personad,
// which then serves instead (server/internal/hub/web.go `webFrom`; docs/web/web.md "Running it"). A dot file: never served.
const buildStamp: Plugin = {
  name: "build-stamp",
  apply: "build",
  generateBundle() {
    const epoch = Number(process.env.SOURCE_DATE_EPOCH);
    const at = Number.isFinite(epoch) && epoch > 0 ? new Date(epoch * 1000) : new Date();
    this.emitFile({ type: "asset", fileName: ".build.json", source: JSON.stringify({ built_at: at.toISOString() }) + "\n" });
  },
};

// Build only: sw.js must not import anything (src/sw-entry-check.ts); the build fails, saying why and how to fix it.
const classicWorker: Plugin = {
  name: "classic-worker",
  apply: "build",
  generateBundle(_, bundle) {
    const sw = bundle["sw.js"];
    const problem = sw?.type === "chunk" ? classicWorkerProblem(sw.code, [...sw.imports, ...sw.dynamicImports]) : undefined;
    if (problem) this.error(problem);
  },
};

// KaTeX's CSS (src/ui/stream/math.ts) lists each font as woff2, woff and ttf. Every browser the build targets (es2022)
// takes woff2, so the other two are only bytes in every personad: drop them from @font-face, and Rollup no longer
// emits those 40 files. The build fails if a KaTeX update writes its fonts some other way.
const katexFonts: Plugin = {
  name: "katex-fonts",
  enforce: "pre",
  transform(code, id) {
    if (!/\/katex\/dist\/katex(?:\.min)?\.css$/.test(id.split("?")[0])) return;
    const css = code.replace(/,\s*url\([^)]*\)\s*format\(["'](?:woff|truetype)["']\)/g, "");
    if (/\.(?:woff|ttf)\b/.test(css) || !css.includes(".woff2")) this.error(`katex-fonts: ${id} still lists woff or ttf fonts, or no woff2`);
    return { code: css, map: null };
  },
};

// The lists of files beside each lazy import, without those the asking chunk has loaded already.
const lazyPreloads = preloadLists();

// A module id as the bundler writes it: fileURLToPath gives backslashes on Windows, module ids forward slashes (#25293).
const src = (path: string) => normalizePath(fileURLToPath(new URL(`./src/${path}`, import.meta.url)));
/** The files of the "modules-standalone" chunk (codeSplitting below); none in the core-only lane, which builds no module. */
const STANDALONE_CHUNK: ReadonlySet<string> = new Set(CORE_ONLY ? [] : [
  src("modules/standalone.ts"), src("core/module-switch.ts"), src("core/module-flags.ts"),
  ...[...new Set(standalonePages().map((p) => p.module))].map((id) => src(`modules/${id}/module.ts`)),
]);
/** The pages lazyPage loads at idle: startup-preload finds them while it transforms, before Rolldown cuts the chunks. */
const IDLE_PAGES = new Set<string>();
// The module whose lazy imports app-after-render.ts asks for right after the first render (startupPreload keeps their
// files with the service worker's shell).
const AFTER_PAINT = "/src/views/after-paint.tsx";
const MODULE_CODE = src("core/module-code.ts");
const STARTUP_AFTER_PAINT_IDS = STARTUP_AFTER_PAINT.map(src);
// Heavy or Markdown-parser early entries that stay in their own chunks rather than coalescing into chat-early.
const HEAVY_EARLY_EXCLUDES = [
  src("ui/Markdown.tsx"),
  src("views/extensions/ViewMarkdown.tsx"),
  src("views/extensions/ViewBody.tsx"),
  src("views/extensions/ExtensionChart.tsx"),
  src("views/chat/Interactions.tsx"),
  src("views/chat/ChatNavRail.tsx"),
];
const HEAVY_EARLY_SET = new Set(HEAVY_EARLY_EXCLUDES);
const CHAT_EARLY_ROOTS = [...earlyEntryIds].filter((id) => !HEAVY_EARLY_SET.has(id)).sort();
// Light __personaI18nRest notices, banners, and auxiliary chat/sidebar views coalesced into one post-paint chunk.
const CHAT_RARE_ROOTS = [
  "ui/ArchivedNotice.tsx",
  "views/chat/TakeoverAction.tsx",
  "views/chat/ClosedTaskNotice.tsx",
  "views/chat/PutInTerminal.tsx",
  "views/chat/ItemsUpdatingNotice.tsx",
  "views/chat/BackgroundFoldGroup.tsx",
  "views/chat/PinnedAnchorBar.tsx",
  "views/chat/GoalBar.tsx",
  "views/chat/HandoffBack.tsx",
  "views/chat/InboxBack.tsx",
  "views/chat/NotFoundNotice.tsx",
  "views/chat/SessionChangeStatus.tsx",
  "views/ShellQuestionCard.tsx",
  "views/chat/EarlierStretches.tsx",
  "views/chat/CodexReadOnlyLine.tsx",
  "views/shell/chat/ReadOnlyAgentLine.tsx",
  "views/chat/UltracodeLostNote.tsx",
  "views/chat/ModelFallbackCard.tsx",
  "views/chat/AgyQuotaNotice.tsx",
  "views/chat/CheckpointForkBar.tsx",
  "views/DeletedConversation.tsx",
  "views/chat/RewindSlot.tsx",
  "views/chat/SourceMessage.tsx",
  "views/ConversationGroupEditor.tsx",
].map(src);

// Heavy or isolated modules that must never be absorbed into (or statically pulled by) lightweight shared buckets.
const SHARED_HEAVY_RE = /\/node_modules\/|\/src\/(?:admin\/|lib\/(?:html-runtime|sentry|lowlight|markdown-|mermaid-|code-view|password|pptx|video-compress|selection-snapshot|ui-placements-)|ui\/(?:Markdown|markdown-|stream\/|HtmlCard|AssistantCard|model-panel\/)|views\/extensions\/(?:ViewMarkdown|CodeViews|DiffReview|ExtensionWebBundleHost)|views\/settings-v2\/(?:interface-layout-|layout-workbench\/)|views\/tasks\/TaskDetailView|views\/session\/files\/(?:FileView|FilesPanel)|views\/session\/terminal\/TerminalPanel|views\/inbox\/LarkThread|modules\/recording\/MeetingsPage)/;
const LIB_AGENTS_RE = /\/src\/lib\/(?:agent|session|launcher|model|worktree|terminal|runtime|execution|provider|quota|usage|agy|codex|claude|paseo|opencode|herdr|engine|permission)[^/]*\.tsx?$/;
const LIB_CHAT_RE = /\/src\/lib\/(?:conversation|chat|assistant|reply|rewind|comment|handoff|forward|tool|approval|answer|background|card|stream|transcript|message|turn|context|composer|attachment|prompt|starred|pinned|draft|fold|quote|timeline|mention|voice)[^/]*\.tsx?$/;
const LIB_WORK_RE = /\/src\/lib\/(?:task|todo|inbox|lark|mail|routine|schedule|brief|review|subscription|capture|direction|meeting|recap|alarm)[^/]*\.tsx?$/;
const LIB_PLATFORM_RE = /\/src\/lib\/(?:machine|extension|settings|workspace|file|git|diff|code|knowledge|kb|memory|space|share|link|dev|hub|node|plugin|mcp|auth|ssh|cloud|update|mirror|backup|deploy|diagnostic|browser|desktop|push)[^/]*\.tsx?$/;
const LIB_COMMON_RE = /\/src\/(?:lib\/[^/]+\.tsx?$|lib\/configuration\/|lib\/rum\/|core\/|i18n\/|text-lookup\/)/;
const MODULE_SHARED_RE = /\/src\/modules\/([^/]+)\//;

function matchDomainViewShared(id: string): string | null {
  const mod = MODULE_SHARED_RE.exec(id);
  if (mod) return `module-${mod[1]}-shared`;
  if (id.includes("/src/views/settings/") || id.includes("/src/views/settings-v2/") || id.includes("/src/lib/settings/")) return "views-settings-shared";
  if (id.includes("/src/views/assistant/")) return "views-assistant-shared";
  if (id.includes("/src/views/agents/")) return "views-agents-shared";
  if (id.includes("/src/views/machines/")) return "views-machines-shared";
  if (id.includes("/src/views/session/")) return "views-session-shared";
  if (id.includes("/src/views/tasks/") || id.includes("/src/features/tasks/") || id.includes("/src/views/todos/")) return "views-tasks-shared";
  if (id.includes("/src/views/inbox/") || id.includes("/src/views/messages/")) return "views-inbox-shared";
  if (id.includes("/src/views/knowledge/")) return "views-knowledge-shared";
  if (id.includes("/src/views/extensions/")) return "views-extensions-shared";
  if (id.includes("/src/views/link/") || id.includes("/src/views/spaces/") || id.includes("/src/views/terminal/")) return "views-workspace-shared";
  if (id.includes("/src/features/external-sources/")) return "external-sources-shared";
  if (id.includes("/src/sharing/")) return "sharing-shared";
  if (id.includes("/src/pages/")) return "pages-shared";
  return null;
}

const SHARED_STRICT_PROTECTED_ROOTS = [
  src("lib/back-close.ts"),
  src("lib/error-reports-start.ts"),
  ...(CORE_ONLY ? [] : standalonePages().map((p) => src(`modules/${p.module}/standalone.tsx`))),
];
const SHARED_PROTECTED_ROOTS = [
  ...earlyEntryIds,
  ...STARTUP_AFTER_PAINT_IDS,
  MODULE_CODE,
  src("views/after-paint.tsx"),
];
const SHARED_PROTECTED_DYNAMIC_ROOTS = [
  src("views/after-paint.tsx"),
  ...(CORE_ONLY ? [] : chatSlotModules().map((id) => src(`modules/${id}/module.ts`))),
];

export default defineConfig({
  // Under Vitest the catalogs reach the tests' module runner as files it reads (web/i18n-catalogs.ts, the file form).
  plugins: [coreOnly(), reactModules, testWorkerLimit(), katexFonts, environment.VITEST ? i18nTestCatalogs : i18nCatalogs, pageTokensPlugin, react(), tailwindcss(), adminFallback, showcaseImages, startupPreload(IDLE_PAGES), holdLazyImports, classicWorker, buildStamp, thirdPartyLicenses, browserExtensionAsset(),
    compatBootstrap(fileURLToPath(new URL("./public/compatibility-bootstrap.js", import.meta.url))), lazyPreloads.plugin, sourceOffsets()],
  // Text size (src/lib/text-scale.ts): font sizes become calc(size * var(--text-scale, 1)), after Tailwind wrote them.
  // Group-has selectors in a shape Chrome can narrow (src/lib/has-selectors.ts).
  css: { postcss: { plugins: [textScale(), hasSelectors()] } },
  server: {
    host: "127.0.0.1",
    // web/ is a sub-package of the Go monorepo (its own package-lock makes Vite's workspace-root
    // search stop at web/), but production code and tests import JSON schemas from the repository-root
    // schema/ directory via ?raw (e.g. src/lib/extension-ui-stream.ts). Vite 7.3's transform-time
    // fs access check denies those ids under the default allow root; allow the repository root, which
    // also covers web/. The default fs.deny list (.env, .git, ...) still applies.
    fs: { allow: [fileURLToPath(new URL("..", import.meta.url))] },
    proxy: { "/api": { target: hub, changeOrigin: true, ws: true } },
  },
  // The bundle's files are relative to the page's <base>, which the hub points at the sub-path a reverse proxy serves
  // it under (docs/web/web.md "Subpath"); at the root that is "/", as before.
  base: "./",
  // The terminal loads xterm only when opened: pre-bundle it, or the first open in dev re-optimizes and reloads the page.
  // QuickJS too (the html card worker, #4215): found on the first card instead, it reloads the page mid-session.
  optimizeDeps: { include: ["quickjs-emscripten-core", "@jitl/quickjs-wasmfile-release-sync/ffi", "@jitl/quickjs-wasmfile-release-sync/emscripten-module", "@xterm/xterm", "@xterm/addon-fit", "@xterm/addon-clipboard", "@xterm/addon-web-links", "@xterm/addon-search", "@xterm/addon-webgl"] },
  // Tests run in zh-Hans, the source language, so their expectations read like the interface (src/i18n/test-setup.ts).
  // Node 25+ has its own localStorage, undefined without --localstorage-file, and it hides jsdom's: turn it off.
  // A node_modules that isn't what package-lock.json pins stops the run before any test (scripts/installed-deps.mjs, #4776).
  // The core-only lane (web/core-only.ts, #13932) leaves the modules' own tests out: their code is not in that build.
  // Each test file's worker reuses the code V8 compiled for jsdom, React and Vitest in earlier ones (src/test-compile-cache.ts).
  test: {
    globalSetup: ["scripts/installed-deps.mjs"],
    setupFiles: ["src/i18n/test-setup.ts", "src/test-compile-cache.ts", "src/ui/icon-library/test-setup.ts", "src/views/inbox/draft-cache.test-setup.ts"],
    env: testCompileCacheEnv(),
    execArgv: ["--no-experimental-webstorage"],
    // Cold `beforeAll(() => loadPages())` hooks transform ~150 lazy modules on fresh workers; under parallel CI load
    // that occasionally crosses Vitest's 10s default hookTimeout, and cold dynamic imports inside test bodies can
    // occasionally cross the 5s default testTimeout.
    hookTimeout: 30_000,
    testTimeout: 15_000,
    // A late console line (a React act warning from a lazy chunk that settles as the file ends) is forwarded to the
    // runner over the worker's RPC; if the worker is already closing, Vitest fails the whole run with
    // EnvironmentTeardownError even though every test passed. Writing straight to the worker's stdio has no RPC to race.
    disableConsoleIntercept: true,
    exclude: [...configDefaults.exclude, "e2e/ui/**", ...(CORE_ONLY ? ["src/modules/**"] : [])],
  },
  build: {
    target: "es2022",
    sourcemap: false,
    chunkSizeWarningLimit: 900,
    modulePreload: lazyPreloads.modulePreload,
    rolldownOptions: {
      // The service worker (src/sw.ts) is its own entry at a fixed /sw.js: its scope is the folder it's served from.
      input: { main: "index.html", admin: "admin/index.html", sw: "src/sw.ts", fonts: "src/ui/font-startup.ts", "mermaid-frame": "src/lib/mermaid-render-frame.ts" },
      output: {
        entryFileNames: (chunk) => {
          if (chunk.name === "sw" || chunk.name === "mermaid-frame") return "[name].js";
          return chunk.name === "admin" ? "admin/assets/[name]-[hash].js" : "assets/[name]-[hash].js";
        },
        chunkFileNames: (chunk) => {
          const tier = /^\0i18n-catalog:(client-early|client-rest):/.exec(chunk.facadeModuleId ?? "")?.[1];
          if (tier) return `assets/${tier}-[hash].js`;
          return adminOnly(chunk.moduleIds) ? "admin/assets/[name]-[hash].js" : "assets/[name]-[hash].js";
        },
        // src/chunk-groups.ts: main.tsx's static dependencies in two chunks (entry-shared, which the admin page also
        // loads, and entry-first), what App loads at start in one chunk, one per page loaded at idle, and what main.tsx
        // reads before App of the modules with a page of their own (src/modules/standalone.ts, the descriptors it
        // lists, this browser's switch, the flag names) in one: App shares all of it, and main.tsx's top-level await
        // keeps shared code out of main's own chunk, so it would be four chunks under 1 KB, which the first screen
        // counts uncompressed (src/startup-preload.ts firstScreenBytes).
        codeSplitting: codeSplitting({
          entries: {
            main: src("main.tsx"),
            admin: src("admin/main.tsx"),
            sw: src("sw.ts"),
            fonts: src("ui/font-startup.ts"),
          },
          app: [src("ui/extension-theme-provider.tsx"), src("App.tsx")],
          idle: IDLE_PAGES,
          standalone: STANDALONE_CHUNK,
          mermaid: normalizePath(fileURLToPath(import.meta.resolve("mermaid"))),
          named: {
            // Vite adds its modulepreload polyfill to both HTML entries: 670 B, too small to compress in a chunk of its own.
            "entry-shared": ["\0vite/modulepreload-polyfill.js"],
            "agent-embed": [src("ui/ReplyBlocks.tsx"), src("lib/agent-embed.ts")],
            // What the picture viewer, the image editor, the file panel's pictures and the enlarged diagram share (#42282):
            // 2 KB in the chunk that was there for image-fit alone. One more chunk is one more entry in app-first's
            // preload map; ImageViewer.tsx imports these last, so the map keeps its order as well.
            "image-fit": [src("lib/image-fit.ts"), src("lib/image-zoom.ts"), src("lib/zoom-gestures.ts")],
            // Co-locate assistant/parts, the route-shared preview atoms and the PanelHeader primitive they reuse
            // so top-level routes do not emit tiny chunks or add preload-map entries to app-first (#28869).
            parts: [
              src("ui/PanelHeader.tsx"),
              src("views/assistant/parts.tsx"),
              src("views/overview-atoms.tsx"),
              src("views/tasks/TasksAtoms.tsx"),
              src("views/agents/AgentsAtoms.tsx"),
              src("views/terminal/TerminalAtoms.tsx"),
              src("views/inbox/InboxAtoms.tsx"),
              src("views/messages/MessagesAtoms.tsx"),
              src("views/assistant/RoutinesAtoms.tsx"),
              src("views/machines-atoms.tsx"),
              src("views/spaces/SpaceAtoms.tsx"),
              src("views/session/files/FilesAtoms.tsx"),
              src("views/link/LinkPanelAtoms.tsx"),
            ],
          },
          coalesced: {
            "chat-early": { roots: CHAT_EARLY_ROOTS, excludeRoots: HEAVY_EARLY_EXCLUDES },
            "chat-rare": { roots: CHAT_RARE_ROOTS, excludeRoots: [...earlyEntryIds] },
          },
          sharedExcludes: {
            strictProtectedRoots: SHARED_STRICT_PROTECTED_ROOTS,
            protectedRoots: SHARED_PROTECTED_ROOTS,
            protectedDynamicRoots: SHARED_PROTECTED_DYNAMIC_ROOTS,
            heavyIds: HEAVY_EARLY_EXCLUDES,
            heavyTest: (id) => SHARED_HEAVY_RE.test(id) || markdownParser.test(id),
          },
          sharedTiers: [
            // Tiers 0-1: non-heavy static helpers already inside `earlyEntryIds` (loaded with client-early and cached
            // right after first paint, so later routes reuse them in 2 chunks instead of ~150 tiny files).
            {
              onlyWithinRoots: [...earlyEntryIds],
              match: (id) => (/\/src\/(?:lib|core|i18n|text-lookup)\//.test(id) ? "early-lib-shared" : null),
            },
            {
              onlyWithinRoots: [...earlyEntryIds],
              match: (id) => (/\/src\/(?:ui|views|features|modules|sharing|pages)\//.test(id) ? "early-ui-shared" : null),
              allowGroups: ["parts", "image-fit", "agent-embed"],
            },
            // Tier 2: pure leaf utility helpers beyond early (zero UI or heavy dependencies).
            {
              match: (id) => (LIB_COMMON_RE.test(id) && !LIB_AGENTS_RE.test(id) && !LIB_CHAT_RE.test(id) && !LIB_WORK_RE.test(id) && !LIB_PLATFORM_RE.test(id) ? "lib-common-shared" : null),
            },
            // Tiers 3-6: domain-scoped lib helpers ordered along their dependency DAG.
            { match: (id) => (LIB_PLATFORM_RE.test(id) ? "lib-platform-shared" : null) },
            { match: (id) => (LIB_AGENTS_RE.test(id) ? "lib-agents-shared" : null) },
            { match: (id) => (LIB_CHAT_RE.test(id) ? "lib-chat-shared" : null) },
            { match: (id) => (LIB_WORK_RE.test(id) ? "lib-work-shared" : null) },
            // Tier 7: lightweight shared UI primitives.
            {
              match: (id) => (id.includes("/src/ui/") ? "ui-shared" : null),
              allowGroups: ["parts", "image-fit", "agent-embed"],
            },
            // Tier 8: shared chat subcomponents.
            {
              match: (id) => (id.includes("/src/views/chat/") ? "views-chat-shared" : null),
              allowGroups: ["parts", "image-fit", "agent-embed"],
            },
            // Tier 9: cross-view shell helpers (top-level views/*.tsx and views/shell/*).
            {
              match: (id) => (/\/src\/views\/(?:[^/]+\.tsx?$|shell\/)/.test(id) ? "views-shell-shared" : null),
              allowGroups: ["parts", "image-fit", "agent-embed"],
            },
            // Tier 10: domain view & per-module shared helpers.
            {
              match: matchDomainViewShared,
              allowGroups: ["parts", "image-fit", "agent-embed"],
            },
          ],
        }),
        assetFileNames: (asset) => ((asset.names ?? []).some((n) => n.startsWith("admin")) ? "admin/assets/[name]-[hash][extname]" : "assets/[name]-[hash][extname]"),
      },
    },
  },
  // Module workers (all workers in src/ use `{ type: "module" }` or AudioWorklet) emit ES chunks so dynamic
  // `import()` calls inside `markdown.worker.ts` (KaTeX, mhchem, core/extended highlight grammars, rehype-highlight)
  // load on demand instead of inlining into one monolithic worker bundle.
  worker: { format: "es" },
});
