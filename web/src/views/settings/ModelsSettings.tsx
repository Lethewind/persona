// Settings › Models: one page per layer of execution instead of one long scroll (models-pages.ts names them).
// The page control is the only thing shared; every page keeps the cards and the #settings-* anchors it had, and
// what is typed on a page stays while another is looked at. Optional feature modules contribute extra pages
// (`modelsPages`) and Computer rows (`settingsRows: ["models.computers"]`) through the module host.
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { enabledModelsPages } from "../../core/module-settings";
import { useModuleStates } from "../../core/module-host";
import { ModuleModelsPage } from "../../core/ModuleModelsPage";
import { SettingsRows } from "../../core/SettingsRows";
import { t } from "../../i18n";
import { Segmented } from "../assistant/parts";
import { useExecutionCatalog } from "../execution/hooks";
import { DiscoveredToolsCard } from "./DiscoveredToolsCard";
import { DefaultLauncherHealthBanner } from "../DefaultLauncherHealthBanner";
import { ExecutionChannelsCard } from "./ExecutionChannelsCard";
import type { OpenIntegrationHandler } from "./extension-detail-jump";
import { ModelConfiguration } from "./ModelConfiguration";
import { ModelGroups } from "./ModelGroups";
import { availableModelsPages, shownModelsPage, type ModelsPage } from "./models-pages";
import { RuntimesCard } from "./RuntimesCard";
import { TocHiddenContext } from "./SettingsToc";

const corePageLabel = (p: ModelsPage): string =>
  p === "connections" ? t("execution.models_page_connections")
    : p === "computers" ? t("execution.models_page_computers")
      : t("execution.models_page_uses");

const corePageHint = (p: ModelsPage): string =>
  p === "connections" ? t("execution.models_page_connections_hint")
    : p === "computers" ? t("execution.models_page_computers_hint")
      : t("execution.models_page_uses_hint");

export interface ModelsSettingsProps {
  /** The page the address asks for (models-pages.ts requestedModelsPage); null: the hub's first. */
  requested: ModelsPage | null;
  onPage: (page: ModelsPage) => void;
  /** The assistant these pages configure: what a hub was found to lack is forgotten when it changes. */
  manager?: string;
  /** The model providers list, the Settings page's own. */
  providers: ReactNode;
  /** The use open in its dialog, and opening or closing one. */
  purpose: string | null;
  onPurpose: (id: string | null) => void;
  onProviders: () => void;
  onJump?: (target: string) => void;
  onOpenIntegration?: OpenIntegrationHandler;
}

export function ModelsSettings({ requested, onPage, manager, providers, purpose, onPurpose, onProviders, onJump, onOpenIntegration }: ModelsSettingsProps) {
  const moduleStates = useModuleStates();
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const extraPages = useMemo(() => enabledModelsPages(), [moduleStates]);
  // A module page whose assistant answers 404 hides itself until the assistant changes.
  const [missingPages, setMissingPages] = useState<ReadonlySet<string>>(() => new Set());
  const markMissing = (key: string) => setMissingPages((prev) => (prev.has(key) ? prev : new Set([...prev, key])));
  const catalog = useExecutionCatalog(undefined, true);
  const pages = availableModelsPages({ catalog: !catalog.missing, missing: missingPages }, extraPages);
  const page = shownModelsPage(requested, pages);
  // A page is drawn when it is first opened, then kept, hidden, while the tab is open: an editor or wizard stays
  // as it was left when the person comes back, as on the one long page this was. Another assistant's pages start over.
  const [opened, setOpened] = useState<readonly ModelsPage[]>([]);
  const drawn = opened.includes(page) ? opened : [...opened, page];
  if (drawn !== opened) setOpened(drawn);
  useEffect(() => {
    setMissingPages(new Set());
    setOpened([]);
  }, [manager]);

  const extraByKey = new Map(extraPages.map((p) => [p.key, p]));
  const pageLabel = (p: ModelsPage) => extraByKey.get(p)?.label() ?? corePageLabel(p);
  const pageHint = (p: ModelsPage) => extraByKey.get(p)?.hint() ?? corePageHint(p);

  const content = (p: ModelsPage) => {
    const extra = extraByKey.get(p);
    if (extra) {
      return <ModuleModelsPage module={extra.module} page={extra.key} onMissing={() => markMissing(extra.key)} onPage={onPage} />;
    }
    switch (p) {
      case "connections":
        return <>
          <section id="settings-providers" className="scroll-mt-4">{providers}</section>
          <section id="settings-execution-channels" className="scroll-mt-4">
            <ExecutionChannelsCard
              catalog={catalog.loading || catalog.error ? undefined : catalog.catalog}
              manager={manager}
              onOpenIntegration={onOpenIntegration}
            />
          </section>
          {/* how the model picker groups these providers' models: an advanced item, folded (principle 2) */}
          <section id="settings-model-groups" className="scroll-mt-4"><ModelGroups /></section>
        </>;
      case "computers":
        return <>
          {/* the four dimensions (docs/assistant/execution-spec.md): the engines each computer runs */}
          <section id="settings-runtimes" className="scroll-mt-4">
            {/* the catalog read above, once it is in: the card reads its own only while that one is on its way or failed */}
            <RuntimesCard catalog={catalog.loading || catalog.error ? undefined : catalog.catalog} />
          </section>
          <section id="settings-discovered-tools" className="scroll-mt-4">
            <DiscoveredToolsCard />
          </section>
          <SettingsRows place="models.computers" />
        </>;
      case "uses":
        return (
          <>
            <section id="settings-model-config" className="scroll-mt-4">
              {/* no section: the row is on the page in view, which stays where it is (#4282) */}
              <ModelConfiguration open={purpose} onOpen={onPurpose} onProviders={onProviders} onJump={onJump} />
            </section>
            {/* The collaboration roles card is the one ModelConfiguration draws (Settings › Models › By purpose),
                only while Labs collaboration_roles is on. There is no second catalog here. */}
          </>
        );
      default:
        return null;
    }
  };

  return (
    <div data-models-page={page}>
      {pages.length > 1 && (
        <Segmented<ModelsPage>
          label={t("execution.models_pages_label")}
          value={page}
          compact
          wrap
          options={pages.map((p) => ({ v: p, label: pageLabel(p) }))}
          onChange={onPage}
        />
      )}
      {/* on the titles' margin, not a card's inset (SettingsHint is a card's) */}
      <p className="mt-2 mb-4 px-1 text-submeta leading-relaxed text-ink-3">{pageHint(page)}</p>
      {page !== "uses" && <DefaultLauncherHealthBanner manager={manager} />}
      {/* No SettingsChapter here: the page control is this tab's outline, and a kept page's chapters would list
          what is not on screen. */}
      {pages.filter((p) => drawn.includes(p)).map((p) => (
        <TocHiddenContext.Provider key={p} value={p !== page}>
          <div data-models-panel={p} hidden={p !== page}>{content(p)}</div>
        </TocHiddenContext.Provider>
      ))}
    </div>
  );
}
