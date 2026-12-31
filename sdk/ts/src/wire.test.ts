import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { connect, type ConnectorTool, type ConnectorToolAccess, type Contributes, type Manifest } from "./index.ts";
import {
  CALLS,
  type AssistantEntryDecision,
  type AssistantEntryNullableBool,
  type AssistantEntryNullableTime,
  type AssistantLedgerEntry,
  type ChannelSendParams,
  type ChannelSendResult,
  type ChannelEditParams,
  parseConnectorToolAccess,
} from "./wire.ts";
import { testFixtures } from "./test-fixtures.ts";

const fixture = new URL("Manifest.custom-contributions.json", testFixtures);

test("connector tool access is a closed generated wire enum", () => {
  const read: ConnectorToolAccess = "read";
  const tool: ConnectorTool = { name: "example_read", description: "Read", input_schema: {}, access: read };
  expect(tool.access).toBe("read");
  expect(parseConnectorToolAccess("write")).toBe("write");
  expect(parseConnectorToolAccess("future_access")).toEqual({ unknown: "future_access" });
});

test("generated contributions keep typed UI and arbitrary JSON keys", async () => {
  const raw = await Bun.file(fixture).json();
  const manifest: Manifest = raw;
  const fields = manifest.contributes!;
  // This object literal must typecheck: custom keys are allowed without weakening the declared UI field's type.
  const contributes: Contributes = {
    ui: fields.ui,
    "example-core.custompoint": fields["example-core.custompoint"],
    "example-core.rules": [{ id: "second", config: { plugin: null, state: [false, "0", 0] } }],
  };
  expect(contributes.ui?.[0].id).toBe("home");
  expect(JSON.parse(JSON.stringify(manifest))).toEqual(raw);
  expect(Object.hasOwn(fields, "__proto__")).toBe(true);
  expect(Object.hasOwn(fields, "constructor")).toBe(true);
  expect(Object.getPrototypeOf(fields)).toBe(Object.prototype);
  expect(Object.hasOwn(Object.prototype, "polluted")).toBe(false);
});

test("SDK manifest and initialize retain custom contributions", async () => {
  const manifest: Manifest = await Bun.file(fixture).json();
  const answers = new Map<string, (frame: any) => void>();
  const connection = connect({
    id: manifest.id,
    version: manifest.version,
    manifest,
    init: (init) => {
      expect(init.info.id).toBe(manifest.id);
      expect(init.granted).toEqual({});
      return manifest.contributes;
    },
  }, (line) => {
    const frame = JSON.parse(line);
    answers.get(frame.id)?.(frame);
  });
  let seq = 0;
  const call = (method: string, params: unknown = {}) => new Promise<any>((resolve) => {
    const id = `custom-${++seq}`;
    answers.set(id, resolve);
    connection.line(JSON.stringify({ id, method, params }));
  });
  try {
    expect((await call("manifest")).result).toEqual(manifest);
    const response = await call("initialize", {
      protocol: 1,
      hub: { build: 0, extension_points: { ui: 2 } },
      extension: { id: manifest.id, version: manifest.version },
      granted: {},
      active: { ui: ["home"], "example-core.custompoint": ["first"], "example-core.rules": ["second"] },
    });
    expect(response.error).toBeUndefined();
    expect(response.result.contributes).toEqual(manifest.contributes);
    expect(Object.getPrototypeOf(response.result.contributes)).toBe(Object.prototype);
    expect(Object.hasOwn(Object.prototype, "polluted")).toBe(false);
  } finally {
    connection.close();
  }
});

test("channel progress receipts settle through a receipt-only edit", () => {
  const send: ChannelSendParams = {
    contribution: "example", ref: "progress", text: "Started", kind: "answer", reply_to: "request", work_pending: true,
  };
  const result = { work_receipt: "receipt" } satisfies ChannelSendResult;
  const settle: ChannelEditParams = { contribution: send.contribution, work_receipt: result.work_receipt };
  expect(CALLS["channel.edit"]).toEqual({ from: "hub", params: "ChannelEditParams", result: "Empty" });
  expect(settle).toEqual({ contribution: "example", work_receipt: "receipt" });
});

test("channel edits require one complete form", () => {
  const edit = { contribution: "example", message_id: "m", text: "" } satisfies ChannelEditParams;
  const receipt = { contribution: "example", work_receipt: "receipt" } satisfies ChannelEditParams;
  expect(edit.text).toBe("");
  expect(receipt.work_receipt).toBe("receipt");
  // @ts-expect-error An edit must say what to change.
  const missing: ChannelEditParams = { contribution: "example" };
  // @ts-expect-error A message edit needs replacement text.
  const incomplete: ChannelEditParams = { contribution: "example", message_id: "m" };
  // @ts-expect-error A receipt must not address a message.
  const mixed: ChannelEditParams = { ...edit, ...receipt };
  // @ts-expect-error A receipt must not carry even an empty replacement.
  const extra: ChannelEditParams = { ...receipt, text: "" };
});

function stripComments(source: string): string {
  return source.replace(/\/\*[\s\S]*?\*\//g, "").replace(/\/\/[^\n]*/g, "");
}

function parseInterfaceFields(wireSource: string, interfaceName: string): string[] {
  const match = wireSource.match(new RegExp(`export interface ${interfaceName} \\{([\\s\\S]*?)\\n\\}`));
  expect(match).not.toBeNull();
  const body = stripComments(match![1]);
  const props: string[] = [];
  for (const line of body.split("\n")) {
    const field = line.match(/^\s{2}([A-Za-z0-9_]+)\??:/);
    if (field) props.push(field[1]);
  }
  return props;
}

function parseStringArrayLiteral(source: string, constName: string): string[] {
  const match = source.match(new RegExp(`const ${constName}\\s*=\\s*\\[([\\s\\S]*?)\\]\\s*as const`));
  expect(match).not.toBeNull();
  return [...match![1].matchAll(/"([^"]+)"/g)].map(m => m[1]);
}

test("renderer native component allowlists match Wire.Component, Wire.View, and Wire.Section", () => {
  const wireSource = readFileSync(new URL("./wire.ts", import.meta.url), "utf8");
  const rendererSource = readFileSync(new URL("./renderer.ts", import.meta.url), "utf8");

  const unionMatch = wireSource.match(/export type Component =([\s\S]*?);/);
  expect(unionMatch).not.toBeNull();
  const componentInterfaces = [...unionMatch![1].matchAll(/\b(\w+Component)\b/g)]
    .map(m => m[1])
    .filter(name => name !== "HtmlComponent");

  const fieldsBlock = rendererSource.match(/const fields = \{([\s\S]*?)\}\s*as const satisfies/);
  expect(fieldsBlock).not.toBeNull();
  const rendererFields = new Map<string, string[]>();
  for (const entry of fieldsBlock![1].matchAll(/([a-z0-9_]+):\s*\[([^\]]*)\]/g)) {
    const keys = [...entry[2].matchAll(/"([^"]+)"/g)].map(m => m[1]);
    rendererFields.set(entry[1], keys);
  }

  const wireTypes = new Set<string>();
  for (const iface of componentInterfaces) {
    const ifaceMatch = wireSource.match(new RegExp(`export interface ${iface} \\{([\\s\\S]*?)\\n\\}`));
    expect(ifaceMatch).not.toBeNull();
    const typeMatch = ifaceMatch![1].match(/\btype:\s*"([^"]+)";/);
    expect(typeMatch).not.toBeNull();
    const nativeType = typeMatch![1];
    wireTypes.add(nativeType);

    const omitted = new Set(["type", "key", "span", "visible"]);
    if (nativeType === "progress") omitted.add("style");
    const expectedProps = parseInterfaceFields(wireSource, iface).filter(p => !omitted.has(p)).sort();
    const actualProps = [...(rendererFields.get(nativeType) ?? [])].sort();
    expect(actualProps).toEqual(expectedProps);
  }
  expect(new Set(rendererFields.keys())).toEqual(wireTypes);

  const viewExcluded = new Set(["sections", "pages", "fallback", "counts", "entry_count", "needs_look"]);
  const expectedViewProps = parseInterfaceFields(wireSource, "View").filter(p => !viewExcluded.has(p)).sort();
  expect(parseStringArrayLiteral(rendererSource, "viewAllowed").sort()).toEqual(expectedViewProps);

  const sectionExcluded = new Set(["items", "key"]);
  const expectedSectionProps = parseInterfaceFields(wireSource, "Section").filter(p => !sectionExcluded.has(p)).sort();
  expect(parseStringArrayLiteral(rendererSource, "sectionAllowed").sort()).toEqual(expectedSectionProps);
});

test("AssistantEntryNullableTime and AssistantEntryNullableBool have narrowed wire types", () => {
  const validTime: AssistantEntryNullableTime = "2026-12-30T12:00:00Z";
  const nullTime: AssistantEntryNullableTime = null;
  const validBool: AssistantEntryNullableBool = true;
  const nullBool: AssistantEntryNullableBool = null;
  expect([validTime, nullTime, validBool, nullBool]).toEqual(["2026-12-30T12:00:00Z", null, true, null]);

  const decision: AssistantEntryDecision = {
    options: ["a"],
    selected: ["a"],
    rejected: [],
    reason: "fit",
    reversible: nullBool,
  };
  const entry: Pick<AssistantLedgerEntry, "expires_at" | "decision"> = {
    expires_at: validTime,
    decision,
  };
  expect(entry.expires_at).toBe("2026-12-30T12:00:00Z");

  // @ts-expect-error AssistantEntryNullableTime rejects numbers
  const badTime: AssistantEntryNullableTime = 42;
  // @ts-expect-error AssistantEntryNullableBool rejects strings
  const badBool: AssistantEntryNullableBool = "true";
  void [badTime, badBool];
});
