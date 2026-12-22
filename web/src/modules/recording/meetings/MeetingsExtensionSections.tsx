// Extension sections on the Meetings page (placement `meetings_section`, docs/extensions/extensions.md "UI slots"):
// renders live declarative views contributed by installed extensions (such as ongoing meetings and calls). Empty views
// and unsupported answers stay visually hidden without unmounting ExtensionUI so `ui.invalidate` and `refresh_after`
// bring new ongoing meetings onto the page automatically and hide them again once they end.
import { Suspense, useCallback, useState } from "react";
import { t } from "../../../i18n";
import { useExtensionSlot } from "../../../lib/extension-slots";
import type { UIView } from "../../../lib/extension-ui";
import type { UIPlace } from "../../../lib/extension-ui-slots";
import { evalBindableBoolean } from "../../../lib/view-expr";
import { cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { ExtensionUI, nameBesideTitle } from "../../../views/extensions/ExtensionSlots";

/** True when a rendered declarative view has at least one visible section with visible items or section chrome. */
export function hasVisibleViewContent(view: UIView | null | undefined): boolean {
  if (!view || !Array.isArray(view.sections) || view.sections.length === 0) return false;
  const model = view.model ?? {};
  return view.sections.some((section) => {
    if (!evalBindableBoolean(section.visible, model, true)) return false;
    const hasVisibleItems = (section.items ?? []).some((item) => evalBindableBoolean(item.visible, model, true));
    return hasVisibleItems || Boolean(section.footer || section.link || section.more);
  });
}

export function MeetingsExtensionSections() {
  const sections = useExtensionSlot("meetings_section");
  const [visibleByKey, setVisibleByKey] = useState<Record<string, boolean>>({});
  const setSectionVisible = useCallback((key: string, visible: boolean) => {
    setVisibleByKey((prev) => (prev[key] === visible ? prev : { ...prev, [key]: visible }));
  }, []);

  if (!sections.length) return null;
  const anyVisible = sections.some((place) => Boolean(visibleByKey[`${place.extension}/${place.id}`]));

  return (
    <div
      role={anyVisible ? "region" : undefined}
      aria-label={anyVisible ? t("recording.meetings_extension_sections") : undefined}
      aria-hidden={!anyVisible || undefined}
      data-testid="meetings-extension-sections"
      data-visible={anyVisible ? "true" : "false"}
      className={cx("flex flex-col gap-4", !anyVisible && "hidden")}
    >
      {sections.map((place) => {
        const key = `${place.extension}/${place.id}`;
        return (
          <MeetingsSection
            key={key}
            place={place}
            sectionKey={key}
            visible={Boolean(visibleByKey[key])}
            onVisibilityChange={setSectionVisible}
          />
        );
      })}
    </div>
  );
}

function MeetingsSection({
  place,
  sectionKey,
  visible,
  onVisibilityChange,
}: {
  place: UIPlace;
  sectionKey: string;
  visible: boolean;
  onVisibilityChange: (key: string, visible: boolean) => void;
}) {
  const [gone, setGone] = useState(false);
  const [drawnTitle, setDrawnTitle] = useState<string>();

  const handleView = useCallback(
    (view: UIView) => {
      setDrawnTitle(view.title?.trim() || undefined);
      onVisibilityChange(sectionKey, hasVisibleViewContent(view));
    },
    [onVisibilityChange, sectionKey],
  );
  const handleHidden = useCallback(() => {
    onVisibilityChange(sectionKey, false);
  }, [onVisibilityChange, sectionKey]);
  const handleMissing = useCallback(() => {
    onVisibilityChange(sectionKey, false);
    setGone(true);
  }, [onVisibilityChange, sectionKey]);

  if (gone) return null;

  const heading = drawnTitle || place.title;
  const name = nameBesideTitle(place.extension_name, heading);

  return (
    <section
      data-extension-section={sectionKey}
      data-visible={visible ? "true" : "false"}
      aria-hidden={!visible || undefined}
      className={cx("flex flex-col gap-1.5", !visible && "hidden")}
    >
      {visible && (
        <div className="flex min-w-0 items-center gap-2 px-1">
          <h2 className="min-w-0 flex-1 truncate text-label font-semibold text-ink-3">{heading}</h2>
          {name && (
            <span data-extension-name className="flex min-w-0 max-w-[45%] shrink-0 items-center gap-1 text-submeta text-ink-3">
              <Icon name="extension" size={11} className="shrink-0" />
              <span className="truncate">{name}</span>
            </span>
          )}
        </div>
      )}
      <Suspense fallback={null}>
        <ExtensionUI
          extension={place.extension}
          ui={place.id}
          bare
          history={false}
          title={place.title}
          pages="open"
          onView={handleView}
          onUnsupported={handleHidden}
          onFailed={handleHidden}
          onMissing={handleMissing}
        />
      </Suspense>
    </section>
  );
}
