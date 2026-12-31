// One chunk of a streaming reply (ported from cindy's StreamingMarkdownChunk): memo keeps a sealed chunk's parse and
// DOM, so only the growing last one goes through Markdown again. With `fade` its words fade in on the message's
// timeline; `plain` (a block fading in once): the words already in are plain text.
import { memo, useMemo } from "react";
import ReactMarkdown, { type Components, type UrlTransform } from "react-markdown";
import type { Element, Root } from "hast";
import type { Pluggable, PluggableList } from "unified";
import { rehypeChunkPathLinks, samePathLinks, type ChunkPathLinks } from "./chunk-path-links";
import { FadeListItem, FadeSpan } from "./FadeSpan";
import { chunkState, rehypeStreamWordFade, type WordFadeState } from "./wordFade";

type StreamChunkProps = {
  start: number;
  content: string;
  remarkPlugins: PluggableList;
  /** The rehype plugins, with the path-link step (if any) in its place. Any other step that reads path answers would
   *  leave sealed chunks stale: they are compared by `links` alone. */
  rehypePlugins: (pathLinks: Pluggable[]) => PluggableList;
  /** What is known of the paths by now, or null when none is linked. */
  links: ChunkPathLinks | null;
  components: Components;
  urlTransform: UrlTransform;
  fade: WordFadeState | null;
  plain?: boolean;
  wholeDocument: boolean;
  /** Render-only metadata: the settle comparator uses these, the Markdown tree does not. */
  streaming: boolean;
  sealed: boolean;
  /** The last fence is still open in the source text, although the streaming repair closed it temporarily. */
  pendingCard?: string;
};

/** Mark only the last matching block: an earlier closed card may have the same language in this chunk. */
function rehypePendingAssistantCard(language: string) {
  return (tree: Root) => {
    let pending: Element | undefined;
    const visit = (node: Root | Element) => {
      for (const child of node.children) {
        if (child.type !== "element") continue;
        if (child.tagName === "pre") {
          const code = child.children.find((n): n is Element => n.type === "element" && n.tagName === "code");
          const classes = code?.properties.className;
          const names = Array.isArray(classes) ? classes : [];
          if (names.some((name) => String(name).toLowerCase() === `language-${language}`)) pending = child;
        }
        visit(child);
      }
    };
    visit(tree);
    if (pending) pending.properties.dataAssistantCardPending = true;
  };
}

function sameStreamChunk(previous: StreamChunkProps, next: StreamChunkProps): boolean {
  // Only a sealed block's fade object may disappear at settlement without a reparse. Its existing DOM finishes the
  // animation naturally. The growing tail, a mid-stream motion change and a one-shot fade still parse again.
  const sameFade = previous.fade === next.fade || (previous.streaming && !next.streaming && previous.sealed && next.sealed && previous.fade !== null && next.fade === null);
  return previous.start === next.start
    && previous.content === next.content
    && previous.remarkPlugins === next.remarkPlugins
    && previous.rehypePlugins === next.rehypePlugins
    && samePathLinks(previous.links, next.links, next.start, next.content)
    && previous.components === next.components
    && previous.urlTransform === next.urlTransform
    && previous.plain === next.plain
    && previous.wholeDocument === next.wholeDocument
    && previous.pendingCard === next.pendingCard
    && sameFade;
}

export const StreamChunk = memo(function StreamChunk({
  start,
  content,
  remarkPlugins,
  rehypePlugins,
  links,
  components,
  urlTransform,
  fade,
  plain = false,
  wholeDocument,
  pendingCard,
}: StreamChunkProps) {
  const state = fade ? chunkState(fade, String(start), wholeDocument) : null;
  const plugins = useMemo<PluggableList>(() => {
    const all = rehypePlugins(links ? [rehypeChunkPathLinks(links, start, content)] : []);
    if (pendingCard) all.push([rehypePendingAssistantCard, pendingCard]);
    if (state) all.push([rehypeStreamWordFade, state, plain]);
    return all;
  }, [rehypePlugins, links, start, content, state, plain, pendingCard]);
  const fadeComponents = useMemo<Components>(
    () =>
      state
        ? {
            ...components,
            span: (props) => <FadeSpan {...props} fade={state} />,
            li: (props) => <FadeListItem {...props} fade={state} />,
          }
        : components,
    [components, state],
  );
  return (
    <ReactMarkdown remarkPlugins={remarkPlugins} rehypePlugins={plugins} components={fadeComponents} urlTransform={urlTransform}>
      {content}
    </ReactMarkdown>
  );
}, sameStreamChunk);
