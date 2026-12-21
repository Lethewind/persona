// The links in a card's words (card-links.tsx), loaded with the first card words that may hold an address. The chat
// already links a bare address in a message; a card's words are plain text, so this finds the addresses with the
// chat's own boundary (short-links.ts) and draws each as a link that opens where chat links open (lib/links.ts): a page
// of this app in place, any other site in a new tab. Only http(s) addresses are read, and nothing else in the words is
// read as Markdown.
import { Fragment } from "react";
import { linkRoute } from "../../lib/links";
import { clickLink, linkHref } from "../../lib/link-more";
import type { CardLinkOptions } from "./card-links";
import { bareLinkParts, shortLinkLabel } from "./short-links";

/** Past this many characters an address shows its short label ("example.com/…/report"), the whole of it on hover. */
const LONG = 48;

/** The chat's link look (as LarkThread's links), from utilities the app's stylesheet already has: a card's links add no
 *  rule to the first screen's CSS. On an ink-filled (chosen) row a link keeps the row's own colour. */
const LOOK = "underline underline-offset-[3px] transition-colors [overflow-wrap:anywhere]";
const ACCENT = "text-accent-ink decoration-accent-ink/35 hover:decoration-accent-ink";

/** The href a card draws for an address it read: undefined for one that is no link (unsafe, or not a web page). */
function cardHref(url: string): string | undefined {
  return linkRoute(url).kind === "none" ? undefined : linkHref(url);
}

/** `text` with each web address in it a link. */
export default function CardLinkParts({ text, whole = false, inverse = false }: CardLinkOptions & { text: string }) {
  return bareLinkParts(text).map((p, i) => {
    const href = p.url && cardHref(p.url);
    if (!p.url || !href) return <Fragment key={i}>{p.text}</Fragment>;
    const url = p.url;
    const short = !whole && url.length > LONG ? shortLinkLabel(url) : url;
    return (
      // pointer-events-auto: an option's words let presses through to the button under them (Choice.tsx), not its links
      <a key={i} href={href} title={short === url ? undefined : url} target="_blank" rel="noopener noreferrer" data-card-link
        className={`pointer-events-auto ${LOOK}${inverse ? "" : ` ${ACCENT}`}`} onClick={(e) => clickLink(e, url)}>
        {short}
      </a>
    );
  });
}
