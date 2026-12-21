// A picture in outward words (ui/Markdown.tsx `outward`, #24195): never loaded, as loading it tells its host who looked,
// a link naming its host instead. Its own chunk with its words, loaded only when outward words hold a picture.
import type { ComponentProps } from "react";
import { t } from "../i18n";
import { linkHref } from "../lib/link-more";
import { outwardPlace } from "./outward-place";

export function OutwardImage({ src, alt }: ComponentProps<"img"> & { node?: unknown }) {
  const where = typeof src === "string" ? src : undefined;
  return (
    <a href={where ? linkHref(where) : undefined} title={where} target="_blank" rel="noreferrer noopener" data-outward-image>
      {t("ui-markdown.outward_image", { host: outwardPlace(where) })}{alt ? ` · ${alt}` : ""}
    </a>
  );
}
