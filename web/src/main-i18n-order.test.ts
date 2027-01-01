// @vitest-environment node
// Ensures main.tsx never evaluates app-first (e.g. via ./lib/back-close, which Rolldown merges into app-first alongside
// modules that call t() at module scope such as lib/state-labels.ts and lib/agent-filter.ts) before startI18n()/initI18n()
// resolves. If app-first evaluates while catalogs[lang] is still empty, STATE_LABEL.unread and AGENT_FILTERS permanently
// freeze to raw keys like "lib-state-labels.unread" for the lifetime of the tab.
import { existsSync, readFileSync, statSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import { describe, expect, it } from "vitest";
import { holdGate } from "../hold-lazy-imports";

const SRC_DIR = dirname(fileURLToPath(import.meta.url));
const MAIN_PATH = resolve(SRC_DIR, "main.tsx");

function parseFile(filePath: string): ts.SourceFile {
  return ts.createSourceFile(filePath, readFileSync(filePath, "utf8"), ts.ScriptTarget.Latest, true, filePath.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
}

function dynamicImportsIn(node: ts.Node): string[] {
  const out: string[] = [];
  const visit = (n: ts.Node) => {
    if (ts.isCallExpression(n) && n.expression.kind === ts.SyntaxKind.ImportKeyword) {
      if (!ts.isStringLiteralLike(n.arguments[0])) throw new Error(`Cannot check the startup gate for ${n.getText()}`);
      out.push(n.arguments[0].text);
    }
    ts.forEachChild(n, visit);
  };
  visit(node);
  return out;
}

function containsCall(node: ts.Node, names: ReadonlySet<string>): boolean {
  let found = false;
  const visit = (n: ts.Node) => {
    if (found) return;
    if (ts.isCallExpression(n) && ts.isIdentifier(n.expression) && names.has(n.expression.text)) {
      found = true;
      return;
    }
    ts.forEachChild(n, visit);
  };
  visit(node);
  return found;
}

function resolveLocalModule(fromFile: string, spec: string): string | null {
  if (!spec.startsWith(".")) return null;
  const base = resolve(dirname(fromFile), spec);
  for (const cand of [base, `${base}.ts`, `${base}.tsx`, resolve(base, "index.ts"), resolve(base, "index.tsx")]) {
    if (existsSync(cand) && statSync(cand).isFile()) return cand;
  }
  return null;
}

function staticClosure(entryFile: string): Set<string> {
  const seen = new Set<string>();
  const stack = [entryFile];
  while (stack.length > 0) {
    const file = stack.pop()!;
    if (seen.has(file)) continue;
    seen.add(file);
    const sf = parseFile(file);
    for (const stmt of sf.statements) {
      if (ts.isImportDeclaration(stmt) && stmt.importClause?.isTypeOnly) continue;
      if (ts.isExportDeclaration(stmt) && stmt.isTypeOnly) continue;
      if ((ts.isImportDeclaration(stmt) || ts.isExportDeclaration(stmt)) && stmt.moduleSpecifier && ts.isStringLiteral(stmt.moduleSpecifier)) {
        const target = resolveLocalModule(file, stmt.moduleSpecifier.text);
        if (target) stack.push(target);
      }
    }
  }
  return seen;
}

it("keeps the link picker's startup state independent of the early document helpers", () => {
  // ChatView needs to close the picker synchronously even when its lazy overlay fails.
  const state = staticClosure(resolve(SRC_DIR, "lib/link-routing-picker-state.ts"));
  expect(state.has(resolve(SRC_DIR, "lib/link-more.ts"))).toBe(false);
});

// Main chat defers rest until it shows messages. Its first cache read waits for every import in loadReconcile (#51004).
it("lets every lazy dependency of loadReconcile run on the early catalog", () => {
  const file = resolve(SRC_DIR, "views/chat/useTranscript.ts");
  const loader = parseFile(file).statements.find((s) => ts.isFunctionDeclaration(s) && s.name?.text === "loadReconcile");
  expect(loader).toBeDefined();
  const imports = dynamicImportsIn(loader!);
  expect(imports).not.toHaveLength(0);
  for (const spec of imports) {
    const target = resolveLocalModule(file, spec);
    expect(target, `could not resolve ${spec} from useTranscript.ts`).not.toBeNull();
    expect(holdGate(file, target!.replace(/\\/g, "/")), spec).toBe("__personaI18nEarly");
  }
});

describe("main.tsx i18n startup ordering", () => {
  const main = parseFile(MAIN_PATH);

  const findI18nPromiseAll = (): ts.AwaitExpression | null => {
    let match: ts.AwaitExpression | null = null;
    const visit = (n: ts.Node) => {
      if (match) return;
      if (
        ts.isAwaitExpression(n) &&
        ts.isCallExpression(n.expression) &&
        ts.isPropertyAccessExpression(n.expression.expression) &&
        ts.isIdentifier(n.expression.expression.expression) &&
        n.expression.expression.expression.text === "Promise" &&
        n.expression.expression.name.text === "all" &&
        n.expression.arguments.length === 1 &&
        ts.isArrayLiteralExpression(n.expression.arguments[0]) &&
        containsCall(n.expression.arguments[0], new Set(["startI18n", "initI18n"]))
      ) {
        match = n;
        return;
      }
      ts.forEachChild(n, visit);
    };
    visit(main);
    return match;
  };

  it("imports no module of the app alongside startI18n/initI18n", () => {
    const awaited = findI18nPromiseAll();
    expect(awaited, "expected main.tsx to await Promise.all([startI18n/initI18n, ...])").not.toBeNull();
    const arrayArg = ((awaited!.expression as ts.CallExpression).arguments[0]) as ts.ArrayLiteralExpression;
    const i18nNames = new Set(["startI18n", "initI18n"]);

    const parallelLocals: string[] = [];
    for (const el of arrayArg.elements) {
      if (containsCall(el, i18nNames)) continue;
      for (const spec of dynamicImportsIn(el)) {
        if (spec.startsWith(".")) parallelLocals.push(spec);
      }
    }

    expect(parallelLocals).toEqual([]);
  });

  it("runs lib/pwa from the entry, ahead of the strings, so it reads none", () => {
    const pwa = resolve(SRC_DIR, "lib/pwa.ts");
    expect(staticClosure(MAIN_PATH)).toContain(pwa);
    expect(staticClosure(pwa)).not.toContain(resolve(SRC_DIR, "i18n/index.ts"));
  });

  it("awaits ./lib/back-close after startI18n/initI18n resolves and before reading routes or mounting App", () => {
    const awaited = findI18nPromiseAll();
    expect(awaited).not.toBeNull();

    let backCloseAwait: ts.AwaitExpression | null = null;
    let standalonePos = -1;
    let appImportPos = -1;
    const earlyDynamicImports: string[] = [];

    const visit = (n: ts.Node) => {
      if (
        ts.isCallExpression(n) &&
        n.expression.kind === ts.SyntaxKind.ImportKeyword &&
        n.arguments.length === 1 &&
        ts.isStringLiteral(n.arguments[0]) &&
        n.getStart(main) < awaited!.getStart(main)
      ) {
        earlyDynamicImports.push(n.arguments[0].text);
      }
      if (ts.isAwaitExpression(n) && n !== awaited && dynamicImportsIn(n.expression).includes("./lib/back-close")) {
        backCloseAwait = n;
      }
      if (standalonePos < 0 && ts.isCallExpression(n) && ts.isIdentifier(n.expression) && n.expression.text === "standalonePage") {
        standalonePos = n.getStart(main);
      }
      if (appImportPos < 0 && ts.isCallExpression(n) && n.expression.kind === ts.SyntaxKind.ImportKeyword && n.arguments.length === 1 && ts.isStringLiteral(n.arguments[0]) && n.arguments[0].text === "./App") {
        appImportPos = n.getStart(main);
      }
      ts.forEachChild(n, visit);
    };
    visit(main);

    expect(earlyDynamicImports, "no dynamic import may run before startI18n/initI18n").toEqual([]);
    expect(backCloseAwait, "expected main.tsx to await import('./lib/back-close')").not.toBeNull();
    expect(backCloseAwait!.expression.getText(main)).toContain("settleOverlayEntry()");
    expect(backCloseAwait!.getStart(main)).toBeGreaterThan(awaited!.getEnd());
    expect(standalonePos).toBeGreaterThan(backCloseAwait!.getEnd());
    expect(appImportPos).toBeGreaterThan(backCloseAwait!.getEnd());
  });
});
