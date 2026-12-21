/// <reference types="node" />
// lib/inbox.ts is on every first screen and needs only statusOf of an item's event. Its lazy half, lib/inbox-more.ts,
// and the Inbox page also use actOnSuggestion and actedText, which live in lib/inbox-suggestion-acts.ts (#36064).
// Importing them from inbox-events.ts put that whole module (the Inbox page's chain, suggestion card and handling
// line helpers) and all of its words on every first screen.
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import early from "../i18n/early-namespaces.json";
import startup from "../i18n/startup-namespaces.json";
import * as events from "./inbox-events";
import { statusOf } from "./inbox-suggestion";
import { actedText, actOnSuggestion } from "./inbox-suggestion-acts";

const read = (file: string) => readFileSync(new URL(file, import.meta.url), "utf8");
const runtimeImport = (from: string) => new RegExp(`^import\\s+(?!type\\b)[^;]*from\\s+["']${from}["']`, "m");

describe("inbox-suggestion", () => {
  it("keeps inbox-events.ts and its words off the first screen", () => {
    expect(read("./inbox.ts")).not.toMatch(runtimeImport("\\./inbox-events"));
    expect(read("./inbox-suggestion.ts")).not.toMatch(runtimeImport("\\./inbox-events"));
    // acting on a suggestion is lazy code's only: neither it nor its words load with the first screen
    expect(read("./inbox-suggestion.ts")).not.toMatch(/^import\s+(?!type\b)/m);
    for (const first of ["./inbox.ts", "./inbox-list.ts", "./inbox-writes.ts"]) {
      expect(read(first)).not.toMatch(runtimeImport("\\./inbox-suggestion-acts"));
    }
    // their words are in the early catalog, not the first screen's: the main conversation's early entries read them
    // before the rest of it, and no first-screen code does (#36209)
    const eventWords = (list: string[]) => list.filter((key) => key === "lib-inbox-events" || key.startsWith("lib-inbox-events."));
    expect(eventWords(startup)).toEqual([]);
    expect(eventWords(early)).toEqual(expect.arrayContaining([
      "lib-inbox-events.agent_continued",
      "lib-inbox-events.agent_started",
      "lib-inbox-events.filed",
      "lib-inbox-events.handed_back",
      "lib-inbox-events.handed_off",
      "lib-inbox-events.instructed",
      "lib-inbox-events.rejected",
      "lib-inbox-events.sent",
      "lib-inbox-events.stale",
      "lib-inbox-events.todo_added",
    ]));
  });

  it("is what inbox-events.ts offers the Inbox page", () => {
    expect(events.statusOf).toBe(statusOf);
    expect(events.actOnSuggestion).toBe(actOnSuggestion);
    expect(events.actedText).toBe(actedText);
  });
});
