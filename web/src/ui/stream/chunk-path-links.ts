// The path links of a streaming reply, per chunk: an answer about a path (lib/path-presence.ts) parses again only the
// chunks that name it, not every sealed one.
import type { Root } from "hast";
import type { Pluggable } from "unified";
import { rehypePathLinks } from "../markdown-rehype";

/** What is known of the paths a reply names. The answers never change: another answer makes another object. */
export type ChunkPathLinks = {
  linkable: (path: string) => boolean;
  /** The files, whose labels are shortened. */
  files: ReadonlySet<string>;
  /** The paths each chunk (by its start) looked up while it was parsed with these answers. */
  asked: Map<number, { content: string; paths: Set<string> }>;
};

/** rehypePathLinks for one chunk, noting the paths its tree depends on. */
export function rehypeChunkPathLinks({ linkable, files, asked }: ChunkPathLinks, start: number, content: string): Pluggable {
  return () => (tree: Root) => {
    const paths = new Set<string>();
    rehypePathLinks((path) => {
      paths.add(path);
      return linkable(path);
    }, (path) => files.has(path))()(tree);
    // Noted by the parse, not by the render that asks for it: React may throw that render away before it parses.
    asked.set(start, { content, paths });
  };
}

/** Whether a chunk drawn with `previous` is the same with `next`: every path it looked up has the same answer. */
export function samePathLinks(previous: ChunkPathLinks | null, next: ChunkPathLinks | null, start: number, content: string): boolean {
  if (previous === next) return true;
  const drawn = previous?.asked.get(start);
  if (!previous || !next || drawn?.content !== content) return false;
  for (const path of drawn.paths) {
    if (previous.linkable(path) !== next.linkable(path) || previous.files.has(path) !== next.files.has(path)) return false;
  }
  return true;
}
