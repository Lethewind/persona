// The bot's token source (docs/extensions/bots.md "Token source"): the status fields read defensively, what counts as a
// configured app, and the "Test and switch" call.
import { afterEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import {
  botConfigured, botStateText, clearAppUpdate, companionValid, secretStored, switchTokenSource, testTokenSource, tokenSourceOf, tokenSourceSwitch,
  upsertCompanion, type CompanionBot, type FeishuBotStatus,
} from "./feishu-bot";

const base = (over: Partial<FeishuBotStatus> = {}): FeishuBotStatus => ({
  enabled: true,
  app_id: "cli_example",
  domain: "https://open.feishu.cn",
  has_secret: true,
  from_config: false,
  features: { main: true, cards: true, all_cards: false, pushes: false, sync: false, agents: false },
  connected: true,
  ...over,
});

const extension = (over: Partial<FeishuBotStatus> = {}): FeishuBotStatus => base({
  has_secret: true,
  configured: true,
  secret_stored: false,
  token_source: "extension",
  token_provider: "example-tokens/lark",
  token_provider_name: "Example tokens",
  token_providers: [{ id: "example-tokens/lark", name: "Example tokens", extension: "example-tokens" }],
  token_status: { at: 1_765_000_000, ok: true, call: "tenant" },
  ...over,
});

afterEach(() => vi.unstubAllGlobals());

describe("tokenSourceOf", () => {
  it("reads a hub from before as the App Secret with no providers", () => {
    expect(tokenSourceOf(base())).toEqual({
      source: "secret", provider: "", providerName: "", providers: [], status: null, configSecretIgnored: false,
      configTokenSourceInvalid: false,
    });
    expect(tokenSourceOf(null).source).toBe("secret");
  });

  it("reads extension mode, its provider and the last result", () => {
    const v = tokenSourceOf(extension({ token_status: { at: 1_765_000_000, ok: false, call: "endpoint", error: "refused" }, config_secret_ignored: true }));
    expect(v).toEqual({
      source: "extension",
      provider: "example-tokens/lark",
      providerName: "Example tokens",
      providers: [{ id: "example-tokens/lark", name: "Example tokens", extension: "example-tokens" }],
      status: { at: 1_765_000_000, ok: false, call: "endpoint", error: "refused" },
      configSecretIgnored: true,
      configTokenSourceInvalid: false,
    });
  });

  it("reads an invalid token_source in the server's configuration file, only in extension mode", () => {
    const invalid = { token_provider: "", token_provider_name: "", config_token_source_invalid: true };
    const v = tokenSourceOf(extension(invalid));
    expect(v.configTokenSourceInvalid).toBe(true);
    expect(v.providerName).toBe("");
    expect(tokenSourceOf(base({ ...invalid, token_source: "secret" })).configTokenSourceInvalid).toBe(false);
    expect(tokenSourceOf({ ...extension(), config_token_source_invalid: "yes" } as unknown as FeishuBotStatus).configTokenSourceInvalid).toBe(false);
  });

  it("clears the app with an empty App ID and nothing else", () => {
    expect(clearAppUpdate()).toEqual({ app_id: "" });
  });

  it("lists the providers in secret mode, and names a provider without a name by its id", () => {
    const v = tokenSourceOf(base({ token_source: "secret", token_providers: [{ id: "a/b", name: "", extension: "a" }] }));
    expect(v.source).toBe("secret");
    expect(v.provider).toBe("");
    expect(v.providers).toEqual([{ id: "a/b", name: "a/b", extension: "a" }]);
  });

  it("drops what it cannot read", () => {
    const odd = {
      ...base(),
      token_source: "magic",
      token_provider: 7,
      token_providers: [null, "x", { name: "no id" }, { id: "ok/one", name: "One" }],
      token_status: { at: "yesterday", ok: true },
      config_secret_ignored: "yes",
    } as unknown as FeishuBotStatus;
    const v = tokenSourceOf(odd);
    expect(v.source).toBe("secret");
    expect(v.providers).toEqual([{ id: "ok/one", name: "One", extension: "" }]);
    expect(v.status).toBeNull();
    expect(v.configSecretIgnored).toBe(false);
  });

  it("falls back to the provider's id when the hub sends no name", () => {
    const v = tokenSourceOf(extension({ token_provider_name: undefined, token_providers: [] }));
    expect(v.providerName).toBe("example-tokens/lark");
  });
});

describe("botConfigured", () => {
  it("is the hub's own judgement, or has_secret from a hub before", () => {
    expect(botConfigured(base())).toBe(true);
    expect(botConfigured(base({ has_secret: false }))).toBe(false);
    expect(botConfigured(extension())).toBe(true);
    expect(botConfigured(extension({ configured: false, has_secret: false }))).toBe(false);
    expect(botConfigured(base({ configured: false }))).toBe(false); // the hub's word wins over has_secret
    expect(botConfigured(null)).toBe(false);
  });

  it("tells a stored secret apart from tokens from an extension", () => {
    expect(secretStored(base())).toBe(true);
    expect(secretStored(base({ has_secret: false }))).toBe(false);
    expect(secretStored(extension())).toBe(false);
    expect(secretStored(null)).toBe(false);
  });

  it("drives the status line: extension mode is not 'no credentials'", () => {
    expect(botStateText(extension())).toBe(t("lib-feishu-bot.state_connected_unpaired"));
    expect(botStateText(base({ has_secret: false }))).toBe(t("lib-feishu-bot.state_no_credentials"));
  });
});

describe("switchTokenSource", () => {
  it("builds the body from the form: the provider, the App ID and platform being edited, never a secret", () => {
    expect(tokenSourceSwitch("example-tokens/lark", { appID: " cli_new ", appSecret: "typed-but-not-sent", domain: "lark" }))
      .toEqual({ provider: "example-tokens/lark", app_id: "cli_new", domain: "lark" });
    expect(tokenSourceSwitch("p/c", { appID: "", appSecret: "", domain: "" })).toEqual({ provider: "p/c" });
  });

  it("posts to the hub and answers the updated status", async () => {
    const answer = extension();
    const fetchSpy = vi.fn(async () => new Response(JSON.stringify(answer), { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchSpy);
    await expect(switchTokenSource({ provider: "example-tokens/lark", app_id: "cli_example" })).resolves.toEqual(answer);
    const [url, init] = fetchSpy.mock.calls[0] as unknown as [string, RequestInit];
    expect(String(url)).toContain("/api/v1/bots/feishu/token-source");
    expect(init.method).toBe("POST");
    expect(JSON.parse(String(init.body))).toEqual({ provider: "example-tokens/lark", app_id: "cli_example" });
  });

  it("tests the saved provider without switching: no app, no provider in the body", async () => {
    const answer = extension();
    const fetchSpy = vi.fn(async () => new Response(JSON.stringify(answer), { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchSpy);
    await expect(testTokenSource()).resolves.toEqual(answer);
    const [url, init] = fetchSpy.mock.calls[0] as unknown as [string, RequestInit];
    expect(String(url)).toContain("/api/v1/bots/feishu/token-source/test");
    expect(init.method).toBe("POST");
    expect(JSON.parse(String(init.body))).toEqual({});
  });

  it("throws with the hub's words when the test fails", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ error: "The extension refused: this app is not set up with it" }), {
      status: 502, headers: { "Content-Type": "application/json" },
    })));
    const { errorText } = await import("./api");
    const err = await switchTokenSource({ provider: "example-tokens/lark" }).catch((e: unknown) => e);
    expect(errorText(err)).toContain("The extension refused: this app is not set up with it");
  });
});

describe("companion bots", () => {
  const bot: CompanionBot = { kind: "inbox", name: "Inbox", icon: "", app_id: "cli_inboxbot01" };

  it("accepts what the hub accepts, counting characters", () => {
    expect(companionValid(bot)).toBe(true);
    expect(companionValid({ ...bot, name: "𠀀".repeat(20), icon: "👨‍👩" })).toBe(true);
    for (const bad of [{ name: "" }, { name: "n".repeat(21) }, { icon: "iiiii" }, { app_id: "app" }, { app_id: "cli_ab" }]) {
      expect(companionValid({ ...bot, ...bad })).toBe(false);
    }
  });

  it("rejects duplicate additions and renames without removing the other app", () => {
    const other: CompanionBot = { ...bot, kind: "other", app_id: "cli_helperbot1" };
    const rows = [bot, other];
    expect(upsertCompanion(rows, bot)).toBeNull();
    expect(upsertCompanion(rows, { ...bot, app_id: other.app_id }, 0)).toBeNull();
    expect(rows).toEqual([bot, other]);
    expect(upsertCompanion([bot], other)).toEqual(rows);
    expect(upsertCompanion(rows, { ...bot, app_id: "cli_another1" }, 0)).toEqual([{ ...bot, app_id: "cli_another1" }, other]);
  });

  it("edits only the selected occurrence of an old repeated app ID", () => {
    const edited = { ...bot, name: "Mail" };
    expect(upsertCompanion([bot, bot], edited, 1)).toEqual([bot, edited]);
  });
});
