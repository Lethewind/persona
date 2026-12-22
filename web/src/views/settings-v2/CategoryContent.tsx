// Category content renderer for Settings v2 (#23352, #23508, #24153, #28869):
// Routes all 19 Settings v2 categories and in-place subpages to their pages,
// each page a chunk of its own behind a PageBoundary and Suspense.
import { Suspense, type ReactNode } from "react";
import type { SettingsV2Route } from "../../lib/settings/compat-routes";
import type { IntegrationsRoute, IntegrationView } from "../../lib/settings-href";
import { Loading } from "../../ui/atoms";
import { PageBoundary } from "../PageBoundary";
import { SettingsAdvancedReveal } from "../settings/SettingsParts";
import type { ModelsPage } from "../settings/models-pages";
import type { SettingsSection } from "../settings/nav";
import {
  AdmissionSettingsPage,
  AgentsPage,
  AppearancePage,
  AssistantPage,
  AutomationPage,
  DevicesPage,
  GeneralPage,
  HubPage,
  IntegrationsPage,
  InterfaceLayoutPage,
  KnowledgePage,
  LabsPage,
  MemoryPage,
  ModelsPageV2,
  NotificationsPage,
  PermissionsPage,
  RepositoriesPage,
  ShortcutSettings,
  SkillsPage,
  backgroundAiPageNode,
} from "./category-pages";
import type { V2CategoryId } from "./registry";

/** One category's page with its own fallback, so a page still loading (or failing to) leaves the others drawn. */
function Lazy({ page, children }: { page: string; children: ReactNode }) {
  return (
    <PageBoundary page={page}>
      <Suspense fallback={<Loading />}>{children}</Suspense>
    </PageBoundary>
  );
}

export interface CategoryNavigationOptions {
  sub?: string | null;
  view?: ModelsPage;
  anchor?: string;
  manager?: string;
  returnToLayout?: { sourceLabel: string };
}

export interface CategoryContentProps {
  category: V2CategoryId;
  sub: string | null;
  isRecoverySubpage: boolean;
  isAdmissionSubpage?: boolean;
  modelsPage: ModelsPage;
  agentSection: SettingsSection | null;
  manager: string | undefined;
  linkedManager: string | undefined;
  search: string;
  revealAdvanced?: boolean;
  phone: boolean;
  integration: IntegrationsRoute | undefined;
  integrationsSplit: boolean;
  parentView: IntegrationView | undefined;
  onNavigate: (cat: V2CategoryId, opts?: CategoryNavigationOptions) => void;
  onOpenIntegration: (next: IntegrationsRoute, action?: "push" | "replace" | "root") => void;
  onGoBack: () => void;
  onPageWide: (wide: boolean) => void;
  onOpenSettingsUrl: (url: string, owner?: string) => void;
}

function CategoryPage({
  category,
  sub,
  isRecoverySubpage,
  isAdmissionSubpage = false,
  modelsPage,
  agentSection,
  manager,
  linkedManager,
  search,
  phone,
  integration,
  integrationsSplit,
  parentView,
  onNavigate,
  onOpenIntegration,
  onGoBack,
  onPageWide,
  onOpenSettingsUrl,
}: CategoryContentProps) {
  const navigateForAssistant: CategoryContentProps["onNavigate"] = (cat, opts) =>
    onNavigate(cat, { ...opts, manager: linkedManager });

  switch (category) {
    case "general":
      return <GeneralPage onModel={() => onNavigate("models", { sub: "translate", view: "uses" })} />;
    case "appearance":
      return <AppearancePage onOpenInterfaceLayout={() => onNavigate("interface-layout")} />;
    case "interface-layout":
      return (
        <InterfaceLayoutPage
          onNavigate={(route: SettingsV2Route, opts) =>
            onNavigate(route.category, {
              sub: route.integrationSub,
              anchor: route.anchor,
              returnToLayout: opts?.returnToLayout,
            })
          }
        />
      );
    case "notifications":
      return <NotificationsPage />;
    case "shortcuts":
      return <ShortcutSettings />;
    case "assistant":
      return <AssistantPage manager={linkedManager} onIntegrations={() => navigateForAssistant("integrations")} />;
    case "memory":
      return (
        <MemoryPage
          manager={linkedManager}
          onOpenPermissions={() => navigateForAssistant("safety", { anchor: "safety-approvals" })}
        />
      );
    case "knowledge":
      return <KnowledgePage manager={linkedManager} />;
    case "automation":
      if (isAdmissionSubpage) return <AdmissionSettingsPage manager={linkedManager} />;
      return (
        <AutomationPage
          manager={linkedManager}
          onTriageModel={() => navigateForAssistant("models", { sub: "agent.triage", view: "uses" })}
          onOpenAdmission={() => navigateForAssistant("automation", { sub: "admission" })}
        />
      );
    case "safety":
      return <PermissionsPage manager={linkedManager} />;
    case "background-ai":
      return backgroundAiPageNode();
    case "models":
      return (
        <ModelsPageV2
          requested={modelsPage}
          manager={manager}
          linkedManager={linkedManager}
          purpose={sub}
          onNavigate={navigateForAssistant}
          onOpenIntegration={onOpenIntegration}
        />
      );
    case "agents":
      return <AgentsPage section={agentSection} manager={linkedManager} />;
    case "repositories":
      return <RepositoriesPage manager={linkedManager} />;
    case "skills":
      return (
        <SkillsPage
          manager={linkedManager}
          onOpenWriteBoundary={() => navigateForAssistant("safety", { anchor: "assistant-write-boundary" })}
          onOpenIntegration={onOpenIntegration}
        />
      );
    case "integrations":
      return (
        <IntegrationsPage
          integration={integration}
          integrationsSplit={integrationsSplit}
          phone={phone}
          parentView={parentView}
          search={search}
          onGoBack={onGoBack}
          onOpenIntegration={onOpenIntegration}
          onPageWide={onPageWide}
          onOpenSettingsUrl={onOpenSettingsUrl}
        />
      );
    case "devices":
      return <DevicesPage onNavigate={(cat) => onNavigate(cat)} />;
    case "hub":
      return (
        <HubPage
          isRecoverySubpage={isRecoverySubpage}
          onOpenRecovery={() => onNavigate("hub", { sub: "recovery" })}
          onBackToHub={() => onNavigate("hub")}
        />
      );
    case "labs":
      return <LabsPage />;
    default:
      return null;
  }
}

export function CategoryContent(props: CategoryContentProps) {
  const page = props.category === "automation" && props.isAdmissionSubpage ? "admission" : props.category;
  return (
    <SettingsAdvancedReveal.Provider value={props.revealAdvanced ?? false}>
      <Lazy page={`settings-${page}`}>
        <CategoryPage {...props} />
      </Lazy>
    </SettingsAdvancedReveal.Provider>
  );
}
