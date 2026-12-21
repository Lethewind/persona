// A group of the sidebar's pages named (SidebarPageList): a new one, the page it was asked from moved into it, or a
// rename. Its own chunk, loaded when a menu asks for it.
import { useState } from "react";
import { t } from "../i18n";
import { setPageGroup, setPageShown } from "../lib/sidebar-pages";
import { addPageGroup, renamePageGroup } from "../lib/sidebar-page-more";
import { Button, Dialog } from "../ui/atoms";

export function PageGroupNameDialog({ open, onClose, ids, initial, rename, page }: { open: boolean; onClose: () => void; ids: readonly string[]; initial: string; /** The group renamed; none: a new one. */ rename?: string; /** A new group's first page. */ page?: string }) {
  const [name, setName] = useState(initial);
  const done = () => {
    const title = name.trim();
    if (!title) return;
    if (rename) renamePageGroup(ids, rename, title);
    else {
      const id = addPageGroup(ids, title);
      if (page) {
        setPageShown(page, true);
        setPageGroup(page, id);
      }
    }
    onClose();
  };
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={rename ? t("sidebar.rename_page_group") : t("sidebar.new_group")}
      width={360}
      footer={
        <div className="flex justify-end gap-2">
          <Button onClick={onClose}>{t("common.cancel")}</Button>
          <Button tone="primary" disabled={!name.trim()} onClick={done}>{t("common.save")}</Button>
        </div>
      }
    >
      <input
        autoFocus
        value={name}
        maxLength={40}
        onChange={(e) => setName(e.target.value)}
        onKeyDown={(e) => { if (e.key === "Enter" && !e.nativeEvent.isComposing) done(); }}
        aria-label={t("sidebar.group_name")}
        placeholder={t("sidebar.group_name")}
        className="h-9 w-full rounded-control bg-field px-3 text-meta text-ink outline-none placeholder:text-ink-3"
      />
    </Dialog>
  );
}
