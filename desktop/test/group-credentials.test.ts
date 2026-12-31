import assert from "node:assert/strict";
import { mkdtemp, readFile, readdir, rm, stat } from "node:fs/promises";
import { createServer } from "node:https";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { CredentialHandoffs, GroupCredentialStore, confirmDeviceToken, isDeviceToken, signInKey } from "../src/group-credentials.js";
import type { CredentialCipher } from "../src/group-credentials.js";
import { applyHubSessionReport, describeHubGroup } from "../src/hub-session-sync.js";
import { singleAddressGroup, toHubGroup } from "../src/hub-group.js";
import type { HubGroup } from "../src/hub-group.js";
import type { ProbeOutcome } from "../src/hub-route.js";
import { parseHubAddress } from "../src/urls.js";
import { makeSelfSignedCert } from "./self-signed-cert.js";

const TOKEN = `jd_${"a1".repeat(24)}`;
const OTHER = `jd_${"b2".repeat(24)}`;
const HOME = "https://192.0.2.10:18662/";
const SPARE = "https://hub.example/";

const cipher: CredentialCipher = {
  available: () => true,
  encrypt: plain => Buffer.from(plain, "utf8").map(byte => byte ^ 0x5a) as Buffer,
  decrypt: sealed => Buffer.from(sealed.map(byte => byte ^ 0x5a)).toString("utf8"),
};

async function store(t: test.TestContext, used: CredentialCipher = cipher) {
  const dir = await mkdtemp(join(tmpdir(), "persona-sign-ins-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const file = join(dir, "hub-sign-ins.json");
  return { dir, file, credentials: new GroupCredentialStore(file, used), reopen: async () => {
    const next = new GroupCredentialStore(file, used);
    await next.load();
    return next;
  } };
}

test("a device token is stored encrypted, private to the user, and survives a restart", async t => {
  const { file, credentials, reopen } = await store(t);
  await credentials.remember("hub-a", TOKEN, HOME);
  const raw = await readFile(file, "utf8");
  assert.ok(!raw.includes(TOKEN) && !raw.includes("jd_"));
  assert.ok(!Buffer.from(JSON.parse(raw).hubs["hub-a"], "base64").toString("utf8").includes(TOKEN));
  if (process.platform !== "win32") {
    assert.equal((await stat(file)).mode & 0o777, 0o600);
  }
  const next = await reopen();
  assert.equal(next.tokenFor("hub-a", HOME), TOKEN);
  assert.equal(next.tokenFor("hub-b", HOME), undefined);
});

test("without system encryption the token stays in memory and nothing is written", async t => {
  for (const available of [() => false, () => { throw new Error("keychain locked"); }]) {
    const { dir, credentials, reopen } = await store(t, { ...cipher, available });
    await credentials.remember("hub-a", TOKEN, HOME);
    assert.equal(credentials.tokenFor("hub-a", HOME), TOKEN);
    assert.deepEqual(await readdir(dir), []);
    assert.equal((await reopen()).tokenFor("hub-a", HOME), undefined);
  }
});

test("a token is released only to encrypted addresses listed by a page that holds it or added by the user", async t => {
  const { credentials } = await store(t);
  await credentials.remember("hub-a", TOKEN, HOME);
  assert.equal(credentials.tokenFor("hub-a", SPARE), undefined);
  await credentials.allow("hub-a", "https://stranger.example/", [SPARE]);
  assert.equal(credentials.tokenFor("hub-a", SPARE), undefined);
  await credentials.allow("hub-a", HOME, [SPARE, "http://plain.example/"]);
  assert.equal(credentials.tokenFor("hub-a", SPARE), TOKEN);
  assert.equal(credentials.tokenFor("hub-a", "http://plain.example/"), undefined);
  assert.equal(credentials.tokenFor("hub-a", "https://192.0.2.10:9999/"), undefined);
  await credentials.allowManual("hub-a", "https://manual.example/");
  assert.equal(credentials.tokenFor("hub-a", "https://manual.example/"), TOKEN);
});

test("a new sign-in replaces the token and withdraws it from every other address", async t => {
  const { credentials } = await store(t);
  await credentials.remember("hub-a", TOKEN, HOME);
  await credentials.allow("hub-a", HOME, [SPARE]);
  await credentials.remember("hub-a", OTHER, HOME);
  assert.equal(credentials.tokenFor("hub-a", HOME), OTHER);
  assert.equal(credentials.tokenFor("hub-a", SPARE), undefined);
  assert.equal(await credentials.remember("hub-a", "jp_pairing_code_not_a_device", HOME), false);
  assert.equal(await credentials.remember("hub-a", TOKEN, "http://plain.example/"), false);
  assert.equal(credentials.tokenFor("hub-a", HOME), OTHER);
});

test("signing out removes the stored token, and a rejected token removes only itself", async t => {
  const { dir, credentials, reopen } = await store(t);
  await credentials.remember("hub-a", TOKEN, HOME);
  assert.equal(await credentials.forget("hub-a", OTHER), false);
  assert.equal(credentials.tokenFor("hub-a", HOME), TOKEN);
  assert.equal(await credentials.forget("hub-a", TOKEN), true);
  assert.equal(credentials.has("hub-a"), false);
  assert.deepEqual(await readdir(dir), []);
  assert.equal((await reopen()).has("hub-a"), false);
});

test("a handoff works once, for its own window and exact origin", () => {
  const handoffs = new CredentialHandoffs();
  const handoff = { key: "group-a", hubId: "hub-a", owner: parseHubAddress(SPARE) };
  handoffs.allow(1, handoff);
  assert.equal(handoffs.take(2, SPARE), undefined);
  assert.deepEqual(handoffs.take(1, `${SPARE}assistant`), handoff);
  assert.equal(handoffs.take(1, SPARE), undefined);
  for (const frame of ["https://hub.example:8443/", "http://hub.example/", "https://hub.example.evil.test/", "about:blank", "not a url"]) {
    handoffs.allow(1, handoff);
    assert.equal(handoffs.take(1, frame), undefined, frame);
    assert.equal(handoffs.take(1, SPARE), undefined, `${frame} must use up the handoff`);
  }
  handoffs.allow(1, handoff);
  handoffs.dropGroup("group-b");
  assert.deepEqual(handoffs.take(1, SPARE), handoff);
  handoffs.allow(1, handoff);
  handoffs.dropGroup("group-a");
  assert.equal(handoffs.take(1, SPARE), undefined);
});

test("a token is sent for confirmation only after the server proves the pinned key", async t => {
  const { key, cert, pin } = makeSelfSignedCert();
  const { pin: otherPin } = makeSelfSignedCert();
  const seen: string[] = [];
  const server = createServer({ key, cert }, (request, response) => {
    seen.push(`${request.url} ${request.headers.authorization}`);
    response.writeHead(request.headers.authorization === `Bearer ${TOKEN}` ? 200 : 401).end("[]");
  });
  await new Promise<void>(resolve => server.listen(0, "127.0.0.1", resolve));
  t.after(() => server.close());
  const origin = `https://127.0.0.1:${(server.address() as AddressInfo).port}`;
  const candidate = (fp?: string) => ({ hub: parseHubAddress(origin), center: false, address: 0, allowCenter: true, ...(fp ? { pin: { origin, fp } } : {}) });
  const { signal } = new AbortController();
  assert.equal(await confirmDeviceToken(candidate(otherPin), TOKEN, signal), false);
  assert.equal(await confirmDeviceToken(candidate(), TOKEN, signal), false);
  assert.deepEqual(seen, [], "an unverified server must never receive the token");
  assert.equal(await confirmDeviceToken(candidate(pin), TOKEN, signal), true);
  assert.equal(await confirmDeviceToken(candidate(pin), OTHER, signal), false);
  assert.equal(await confirmDeviceToken({ ...candidate(), hub: parseHubAddress("http://127.0.0.1:9") }, TOKEN, signal), false);
  assert.deepEqual(seen, [TOKEN, OTHER].map(token => `/api/v1/machines Bearer ${token}`));
  assert.equal(isDeviceToken("jv_view_only_link_token_value"), false);
});

async function report(t: test.TestContext, options: { group?: HubGroup; owner?: string; outcome?: ProbeOutcome; current?: () => boolean; signedOut?: () => boolean; latest?: () => HubGroup; mayCheckToken?: () => boolean; accepts?: (address: string, token: string, signal: AbortSignal) => boolean | Promise<boolean> } = {}) {
  const { credentials } = await store(t);
  const owner = parseHubAddress(options.owner ?? HOME);
  const inspected: (string | undefined)[] = [];
  let group = options.group ?? singleAddressGroup(owner);
  const confirmed: string[] = [];
  const key = signInKey({ primary: group.primary, hubId: "hub-a" })!;
  const apply = async (value: unknown) => {
    const update = await applyHubSessionReport(value, {
      owner,
      group: () => group,
      pin: () => undefined,
      current: options.current ?? (() => true),
      signedOut: options.signedOut ?? (() => false),
      credentials,
      inspect: async candidate => { inspected.push(candidate.hubId); return { outcome: options.outcome ?? "answers" }; },
      mayCheckToken: options.mayCheckToken ?? (() => true),
      accepts: async (address, token, signal) => { confirmed.push(address); return await options.accepts?.(address, token, signal) ?? false; },
    });
    const next = update?.(options.latest?.() ?? group);
    if (next) group = next;
    return next;
  };
  return { credentials, inspected, confirmed, key, apply, group: () => group };
}

const HELLO = { hubId: "hub-a", hubName: "Home", endpoints: [HOME, SPARE], mesh: [], deviceToken: TOKEN };

test("a page report is applied after the hub's identity is checked, and shares the sign-in with listed addresses", async t => {
  const { credentials, inspected, key, apply, group } = await report(t);
  assert.ok(await apply(HELLO));
  assert.deepEqual(inspected, ["hub-a"]);
  assert.deepEqual(group().addresses.map(entry => entry.url), [HOME, SPARE]);
  assert.equal(credentials.tokenFor(key, SPARE), TOKEN);
  await apply(HELLO);
  assert.equal(inspected.length, 1, "a known hub needs no second check");
  assert.ok(!JSON.stringify(group()).includes(TOKEN));
});

test("a page that names another hub changes nothing", async t => {
  for (const outcome of ["not_your_hub", "unreachable", "tls_error"] as const) {
    const { credentials, key, apply } = await report(t, { outcome });
    assert.equal(await apply(HELLO), undefined);
    assert.equal(credentials.has(key), false);
  }
  const moved = await report(t, { group: toHubGroup({ primary: HOME, hubId: "hub-a", alt: [SPARE] }) });
  await moved.credentials.remember(moved.key, OTHER, HOME);
  assert.equal(await moved.apply({ ...HELLO, hubId: "hub-b", endpoints: ["https://stranger.example/"] }), undefined);
  assert.deepEqual(moved.inspected, []);
  assert.equal(moved.credentials.tokenFor(moved.key, HOME), OTHER);
  const signedOut = await report(t, { current: () => false });
  assert.equal(await signedOut.apply(HELLO), undefined);
  assert.equal(signedOut.credentials.has(signedOut.key), false);
  const leaving = await report(t, { signedOut: () => true });
  await leaving.apply(HELLO);
  assert.equal(leaving.credentials.has(leaving.key), false, "a sign-out while the token is being saved must remove it");
  const renamed = await report(t, { latest: () => toHubGroup({ primary: HOME, hubId: "hub-b" }) });
  assert.equal(await renamed.apply(HELLO), undefined);
});

test("an unencrypted page, or one without the saved sign-in, can name the hub but not add addresses", async t => {
  const plain = await report(t, { owner: "http://192.0.2.10:18660/" });
  const named = await plain.apply(HELLO);
  assert.equal(named?.hubName, "Home");
  assert.equal(named?.addresses.length, 1);
  assert.equal(plain.credentials.has(plain.key), false);

  const stranger = await report(t, { group: toHubGroup({ primary: HOME, hubId: "hub-a" }) });
  await stranger.credentials.remember(stranger.key, OTHER, SPARE);
  const { deviceToken: _token, ...withoutToken } = HELLO;
  assert.equal((await stranger.apply(withoutToken))?.addresses.length, 1);
  assert.equal(stranger.credentials.tokenFor(stranger.key, HOME), undefined);
});

test("a made-up token cannot replace the saved sign-in or add addresses", async t => {
  const group = toHubGroup({ primary: SPARE, hubId: "hub-a", alt: [HOME] });
  const page = await report(t, { group });
  await page.credentials.remember(page.key, OTHER, SPARE);
  assert.equal((await page.apply({ ...HELLO, endpoints: ["https://stranger.example/"] }))?.addresses.length, 2);
  assert.deepEqual(page.confirmed, [SPARE]);
  assert.equal(page.credentials.tokenFor(page.key, SPARE), OTHER);
  assert.equal(page.credentials.tokenFor(page.key, HOME), undefined);
});

test("a new sign-in at another address replaces the saved one once a trusted address accepts it", async t => {
  const group = toHubGroup({ primary: SPARE, hubId: "hub-a", alt: [HOME] });
  const page = await report(t, { group, accepts: (address, token) => address === SPARE && token === TOKEN });
  await page.credentials.remember(page.key, OTHER, SPARE);
  await page.apply(HELLO);
  assert.equal(page.credentials.tokenFor(page.key, HOME), TOKEN);
  assert.equal(page.credentials.tokenFor(page.key, SPARE), TOKEN);

  let signedIn = true;
  const leaving = await report(t, { group, current: () => signedIn, accepts: () => { signedIn = false; return true; } });
  await leaving.credentials.remember(leaving.key, OTHER, SPARE);
  await leaving.apply(HELLO);
  assert.equal(leaving.credentials.tokenFor(leaving.key, SPARE), OTHER);
});

test("checking a new sign-in stops at the first address that accepts it, skips addresses that are off, and is limited", async t => {
  const silent = "https://silent.example/";
  const off = "https://off.example/";
  const base = toHubGroup({ primary: SPARE, hubId: "hub-a", alt: [HOME, silent, off] });
  const group = { ...base, addresses: base.addresses.map(entry => entry.url === off ? { ...entry, enabled: false } : entry) };
  let stopped = false;
  const page = await report(t, { group, accepts: (address, _token, signal) => address === SPARE || new Promise<boolean>(resolve => {
    signal.addEventListener("abort", () => { stopped = true; resolve(false); });
  }) });
  await page.credentials.remember(page.key, OTHER, SPARE);
  await page.credentials.allow(page.key, SPARE, [silent, off]);
  await page.apply(HELLO);
  assert.equal(stopped, true);
  assert.deepEqual(page.confirmed, [SPARE, silent]);
  assert.equal(page.credentials.tokenFor(page.key, HOME), TOKEN);

  const limited = await report(t, { group, mayCheckToken: () => false, accepts: () => true });
  await limited.credentials.remember(limited.key, OTHER, SPARE);
  await limited.apply(HELLO);
  assert.deepEqual(limited.confirmed, []);
  assert.equal(limited.credentials.tokenFor(limited.key, SPARE), OTHER);
});

test("a new sign-in also covers the user's own addresses, and the same sign-in never returns to a withdrawn one", async t => {
  const vpn = "https://vpn.example/";
  const page = await report(t, { group: toHubGroup({ primary: HOME, hubId: "hub-a", alt: [vpn] }) });
  await page.apply(HELLO);
  assert.equal(page.credentials.tokenFor(page.key, vpn), TOKEN);
  await page.credentials.withdraw(page.key, [vpn]);
  await page.apply(HELLO);
  assert.equal(page.credentials.tokenFor(page.key, vpn), undefined);
});

test("groups that name the same hub never share, replace or remove each other's sign-in", async t => {
  const { credentials } = await store(t);
  const mine = signInKey({ primary: HOME, hubId: "hub-a" })!;
  const copied = signInKey({ primary: "https://stranger.example/", hubId: "hub-a" })!;
  await credentials.remember(mine, TOKEN, HOME);
  await credentials.remember(copied, OTHER, "https://stranger.example/");
  assert.equal(credentials.tokenFor(copied, HOME), undefined);
  assert.equal(credentials.tokenFor(mine, HOME), TOKEN);
  await credentials.forget(copied);
  assert.equal(credentials.tokenFor(mine, HOME), TOKEN);
});

test("a withdrawn address loses the sign-in, and reverse proxy paths stay separate", async t => {
  const { credentials, reopen } = await store(t);
  await credentials.remember("group", TOKEN, "https://proxy.example/hub-a/");
  await credentials.allow("group", "https://proxy.example/hub-a/", [SPARE]);
  assert.equal(credentials.tokenFor("group", "https://proxy.example/other/"), undefined);
  await credentials.withdraw("group", [SPARE]);
  assert.equal(credentials.tokenFor("group", SPARE), undefined);
  assert.equal((await reopen()).tokenFor("group", "https://proxy.example/hub-a/"), TOKEN);
  await credentials.withdraw("group", ["https://proxy.example/hub-a/"]);
  assert.equal(credentials.has("group"), false);
});

test("only the oldest sign-in makes room when the limit is reached after a restart", async t => {
  const { credentials, reopen } = await store(t);
  for (let index = 0; index < 16; index++) await credentials.remember(`group-${index}`, TOKEN, HOME);
  const next = await reopen();
  for (let index = 0; index < 16; index++) assert.ok(next.has(`group-${index}`));
  await next.remember("group-3", OTHER, HOME);
  for (let index = 0; index < 16; index++) assert.ok(next.has(`group-${index}`), `group-${index}`);
  await next.remember("group-16", TOKEN, HOME);
  assert.equal(Array.from({ length: 17 }, (_, index) => next.has(`group-${index}`)).filter(Boolean).length, 16);
  assert.ok(next.has("group-16") && next.has("group-3"));
});

test("the page's group summary has counts and addresses but no keys or hub credentials", () => {
  const group: HubGroup = {
    primary: HOME, hubId: "hub-a", hubName: "Home",
    addresses: [
      { url: HOME, source: "paired", enabled: true, pin: "A".repeat(43) },
      { url: "https://m1.example/", source: "mesh", enabled: true, member: true, memberHubId: "m", memberName: "Studio" },
      { url: "https://m2.example/", source: "mesh", enabled: true, member: true, memberHubId: "m", memberName: "Studio", offline: true },
    ],
  };
  const summary = describeHubGroup(group, "https://m1.example/", true);
  assert.equal(summary.members, 1);
  assert.deepEqual(summary.addresses.map(entry => [entry.inUse, entry.online]), [[false, true], [true, true], [false, false]]);
  assert.ok(!JSON.stringify(summary).includes("A".repeat(43)));
});
