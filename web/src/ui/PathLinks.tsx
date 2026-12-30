// Paths in messages as links (docs/web/web.md "File paths in messages"): images open full screen, HTML reports in a tab,
// and other paths in the file panel at their line. Plain text (a user's message) through PathText; Markdown (an answer) through
// rehypePathLinks, which also links a code span that is a whole path (`src/a.ts:12`).
import { Children, cloneElement, isValidElement, memo, useContext, useMemo, useState, type ReactElement, type ReactNode } from "react";
import { fileDownloadURL } from "../lib/api";
import { BASE } from "../lib/base";
import { isImagePath } from "../lib/files";
import { resolveRef, windowsFilePath } from "../lib/machine-refs";
import { htmlFileViewPath, isHtmlFilePath, machinePath } from "../lib/machine-route";
import { openPanel, useReadOnlyFile, type Panel } from "../lib/panel";
import { decodeURIComponentSafe } from "../lib/uri";
import { fileOpenRoutePath } from "../lib/url-sign";
import { ReplyStreaming } from "./reply-streaming";
import { useReviewSourceContext } from "./review-source-context";
import { PATH_LINE_END, findPathRefs, splitAtRefs, uniquePaths, type PathRef } from "../lib/path-refs";
import { pathStat, usePathLinks, usePathSignature } from "../lib/path-presence";
import { FileImagePreview } from "../views/chat/FileImagePreview";
import { FileGlyph } from "../views/session/files/file-glyph";

type FilePanel = Extract<Panel, { kind: "file" }>;

const graphemes = typeof Intl.Segmenter === "function" ? new Intl.Segmenter(undefined, { granularity: "grapheme" }) : undefined;

/** Keep the glyph with the first letter across line breaks, including in formatted Markdown labels. */
export function prefixGlyph(children: ReactNode, glyph: ReactNode): ReactNode {
  let placed = false;
  function prefix(nodes: ReactNode): ReactNode {
    return Children.map(nodes, (node) => {
      if (placed) return node;
      if (typeof node === "string") {
        const text = node.trimStart();
        if (!text) return node;
        const first = graphemes?.segment(text)[Symbol.iterator]().next().value?.segment ?? String.fromCodePoint(text.codePointAt(0)!);
        const end = node.length - text.length + first.length;
        placed = true;
        return <><span className="path-link-start">{glyph}{node.slice(0, end)}</span>{node.slice(end)}</>;
      }
      if (isValidElement<{ children?: ReactNode }>(node) && node.props.children) {
        return cloneElement(node, undefined, prefix(node.props.children));
      }
      return node;
    });
  }
  const label = prefix(children);
  return placed ? label : <>{glyph}{children}</>;
}

/** Activates the app's preview; ⌘ / Ctrl / middle click is the browser's (the raw file). */
export function openPathRef(e: React.MouseEvent, mid: string, cwd: string | undefined, path: string, line?: number, readOnly?: boolean, sid?: string, open: (file: FilePanel) => void = openPanel) {
  if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  e.preventDefault();
  open({ kind: "file", mid, path: resolveRef(cwd ?? "", path) || path, cwd, line, ...(sid ? { sid } : {}), ...(readOnly ? { readOnly: true } : {}) });
}

/** Where a path link points for the browser itself: tokenless SPA route (HTML reports open in the sandboxed tab viewer;
 *  directories open the machine file browser; other files open via `/file?...` which signs on load). */
export function pathHref(mid: string, cwd: string | undefined, path: string, line?: number, kind?: string) {
  const resolved = resolveRef(cwd ?? "", path) || path;
  if (!line && (!kind || kind === "file") && isHtmlFilePath(resolved)) return htmlFileViewPath(mid, resolved);
  if (kind === "dir") return BASE + machinePath(mid, { subview: "files", path: resolved });
  return fileOpenRoutePath(fileDownloadURL(mid, resolved, cwd, { inline: true }));
}

/** A path that starts outside the computer's own folders and drives. */
const ELSEWHERE = /^[\\/](?:[\\/]|\?\?)/;

/** What a file link shows before and as its label, the same for every kind of file (MachinePathLink here, and Markdown.tsx's
 *  MarkdownReviewLink): the file's glyph, once the computer says the file is there. `path` is the link's address.
 *  A path found in the text was asked about before it became a link (`detected`). A written link asks for itself: its
 *  address is percent-encoded and may hold spaces, so what the text's own paths were asked as need not match it (#39882).
 *  It asks only about the computer's own paths, and not while the reply is being written, when the address may be half
 *  there. */
export function useFileLabel({ mid, cwd, path, detected, children }: { mid: string; cwd?: string; path: string; detected?: boolean; children: ReactNode }) {
  const written = path.split(/[?#]/, 1)[0].replace(PATH_LINE_END, "");
  const asked = detected ? path : windowsFilePath(written) || decodeURIComponentSafe(written);
  const streaming = useContext(ReplyStreaming);
  const ask = !(detected || streaming || ELSEWHERE.test(asked));
  usePathLinks(ask ? mid : undefined, cwd, [asked]);
  usePathSignature(ask ? undefined : mid, cwd, asked); // a link that does not ask (detected, streaming) still follows the answer
  const kind = pathStat(mid, cwd ?? "", asked)?.kind;
  const marked = detected || kind === "file" || kind === "dir";
  return {
    asked,
    kind,
    marked,
    label: marked ? prefixGlyph(children, <FileGlyph name={kind === "denied" ? "" : resolveRef(cwd ?? "", path) || path} dir={kind === "dir"} inline />) : children,
  };
}

export function MachinePathLink({ mid, cwd, path, line, sid, readOnly, title, detected, children }: {
  mid: string;
  cwd?: string;
  path: string;
  line?: number;
  sid?: string;
  readOnly?: boolean;
  title?: string;
  detected?: boolean;
  children: ReactNode;
}) {
  const [preview, setPreview] = useState<FilePanel | null>(null);
  const resolved = resolveRef(cwd ?? "", path) || path;
  const { asked, kind, marked, label } = useFileLabel({ mid, cwd, path, detected, children });
  const html = !line && (!kind || kind === "file") && isHtmlFilePath(resolved);
  return (
    <>
      <a
        href={pathHref(mid, cwd, path, line, kind)}
        title={title ?? (marked ? decodeURIComponentSafe(path) : undefined)}
        target="_blank"
        rel="noreferrer noopener"
        aria-label={detected ? title : undefined}
        className={marked ? "path-link" : undefined}
        onClick={html ? undefined : (e) => openPathRef(e, mid, cwd, path, line, readOnly, sid, (file) => {
          const kind = pathStat(mid, cwd ?? "", asked)?.kind;
          if (isImagePath(file.path) && (!kind || kind === "file")) setPreview(file);
          else openPanel(file, { playVideo: true });
        })}
      >
        {label}
      </a>
      {preview && preview.path === resolved && (
        <FileImagePreview mid={preview.mid} cwd={preview.cwd} pictures={[{ path: preview.path }]} onClose={() => setPreview(null)} onOpenFile={() => openPanel(preview)} />
      )}
    </>
  );
}

/** The paths to ask about for a text (a message, as written: Markdown's code spans are its backticks). */
export function textPaths(text: string): string[] {
  return uniquePaths(findPathRefs(text));
}

/** A streaming text without its last word, which may be a path still being written (/tmp/jar…). */
export function writtenText(text: string): string {
  return text.slice(0, Math.max(0, text.search(/\s\S*$/)));
}

export type PathTextProps = { text: string | (string | ReactElement)[]; mid?: string; cwd?: string; readOnly?: boolean };

/** Plain text with verified paths linked, including the text on both sides of inline references. */
export const PathText = memo(function PathText({ text, mid, cwd, readOnly }: PathTextProps) {
  const inheritedReadOnly = useReadOnlyFile();
  const sourceCtx = useReviewSourceContext();
  const ro = Boolean(readOnly || inheritedReadOnly);
  const entries = useMemo(() => (typeof text === "string" ? [text] : text).map((part) =>
    typeof part === "string" ? { part, refs: mid ? findPathRefs(part) : [] } : part), [text, mid]);
  const paths = useMemo(() => uniquePaths(entries.flatMap((entry) => "refs" in entry ? entry.refs : [])), [entries]);
  const { linkable, key, stat } = usePathLinks(mid, cwd, paths);
  if (!mid || !key) return <>{text}</>;
  const parts = entries.flatMap<string | ReactElement | { ref: PathRef; source: string; shorten: boolean }>((entry) => "refs" in entry ? splitAtRefs(entry.part, entry.refs, linkable).map((p) =>
    typeof p === "string" ? p : { ref: p, source: entry.part, shorten: stat(p.path)?.kind === "file" && !optionValue(entry.part.slice(0, p.start)) }) : [entry]);
  const names = pathNames(parts.flatMap((p) => typeof p !== "string" && "source" in p && p.shorten ? [p.ref.path] : []));
  return (
    <>
      {parts.map((p, i) => {
        if (typeof p === "string" || !("source" in p)) return p;
        const { ref, source } = p;
        return (
          <MachinePathLink
            key={i}
            mid={mid}
            cwd={cwd}
            path={ref.path}
            line={ref.line}
            sid={sourceCtx.assistant ? sourceCtx.sid : undefined}
            readOnly={ro || undefined}
            title={source.slice(ref.start, ref.end)}
            detected
          >
            {pathLabel(source, ref, p.shorten ? names.get(ref.path) : undefined)}
          </MachinePathLink>
        );
      })}
    </>
  );
});

// A command option's value is meaningful as written, even when it links to a file.
export function optionValue(text: string) {
  return /(?:^|\s)-{1,2}[a-zA-Z][\w-]*(?:=|\s+)["'`]?$/.test(text);
}

// Compare suffixes on directory boundaries. Keep the original separators in the label, including Windows backslashes.
export function pathNames(paths: string[]) {
  const all = [...new Set(paths)].map((path) => [path, path.replaceAll("\\", "/")] as const);
  return new Map(all.map(([path, normalized]) => {
    let at = normalized.lastIndexOf("/") + 1;
    while (at > 0 && all.some(([other, candidate]) => other !== path && `/${candidate}`.endsWith(`/${normalized.slice(at)}`))) {
      at = at > 1 ? normalized.lastIndexOf("/", at - 2) + 1 : 0;
    }
    return [path, path.slice(at)];
  }));
}

function pathLabel(text: string, ref: PathRef, name?: string) {
  return name ? name + text.slice(ref.start + ref.path.length, ref.end) : text.slice(ref.start, ref.end);
}
