import { useRouterState } from "@tanstack/react-router";
import { Component, type ReactNode, Suspense, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { isModuleId } from "@/modules/registry";
import type {
  AssistantHintView,
  LazyComponent,
  ResourceContext,
  SettingsPageId,
  ShellModule,
} from "@/modules/types";
import { forgetContribution, lazyContribution } from "./lazy-contribution";
import { messages } from "./messages";
import {
  assistantHints,
  detailTabs,
  type ResolvedDetailTab,
  settingsSections,
  useActiveModules,
  usePermission,
} from "./modules";
import { useOnScreen } from "./on-screen";

// Screens take these from here, with the rest of what modules add; they
// have files of their own so the shell loads them without the rest.
export { lazyContribution } from "./lazy-contribution";
export { type OnScreen, OnScreenProvider, useOnScreen, useShowOnScreen } from "./on-screen";

interface BoundaryProps {
  module: ShellModule;
  onRetry: () => void;
  children: ReactNode;
}

/** Keeps a part a module adds from taking the screen down with it when it fails. */
class Boundary extends Component<BoundaryProps, { error: unknown }> {
  override state = { error: undefined as unknown };

  static getDerivedStateFromError(error: unknown) {
    return { error };
  }

  override render() {
    if (this.state.error !== undefined) {
      return (
        <BoundaryError
          module={this.props.module}
          error={this.state.error}
          onRetry={this.props.onRetry}
        />
      );
    }
    return this.props.children;
  }
}

function BoundaryError({
  module,
  error,
  onRetry,
}: {
  module: ShellModule;
  error: unknown;
  onRetry: () => void;
}) {
  const intl = useIntl();
  return (
    <ErrorState
      title={intl.formatMessage(messages.contributionFailed, {
        module: intl.formatMessage(module.name),
      })}
      error={error}
      onRetry={onRetry}
    />
  );
}

/**
 * A part a module adds to another screen, such as a tab or a settings
 * section: loaded the first time it shows, with a skeleton meanwhile, and
 * failing on its own, with Try again, rather than with the screen.
 */
export function Contribution<P extends object>({
  module,
  load,
  props,
  fallback,
}: {
  module: ShellModule;
  load: LazyComponent<P>;
  props: P;
  fallback?: ReactNode;
}) {
  // Try again loads the part afresh and starts a new boundary, whether it
  // failed to load or to render.
  const [attempt, setAttempt] = useState(0);
  const Part = lazyContribution(load);
  return (
    <Boundary
      key={attempt}
      module={module}
      onRetry={() => {
        forgetContribution(load);
        setAttempt((n) => n + 1);
      }}
    >
      <Suspense fallback={fallback ?? <Skeleton className="h-32 w-full rounded-lg" />}>
        <Part {...props} />
      </Suspense>
    </Boundary>
  );
}

/**
 * The tabs modules add to a kind's detail screens, for a module's own
 * detail screen to show beside its own as the generic screens do.
 */
export function useDetailTabs(kind: string | undefined): ResolvedDetailTab[] {
  const intl = useIntl();
  const modules = useActiveModules();
  const allowed = usePermission();
  return useMemo(
    () => (kind ? detailTabs(modules, kind, intl, allowed) : []),
    [modules, kind, intl, allowed],
  );
}

/** A module's tab about a resource. */
export function DetailTabContent({
  tab,
  context,
}: {
  tab: ResolvedDetailTab;
  context: ResourceContext;
}) {
  return <Contribution module={tab.module} load={tab.tab} props={context} />;
}

/** The sections modules add to a settings page, after the page's own content. */
export function SettingsSections({ page }: { page: SettingsPageId }) {
  const intl = useIntl();
  const modules = useActiveModules();
  const allowed = usePermission();
  return settingsSections(modules, page, intl, allowed).map((section) => (
    <Card key={section.key} aria-labelledby={`section-${section.key}`}>
      <CardHeader>
        <CardTitle id={`section-${section.key}`}>{intl.formatMessage(section.title)}</CardTitle>
        {section.description ? (
          <CardDescription>{intl.formatMessage(section.description)}</CardDescription>
        ) : null}
      </CardHeader>
      <CardContent>
        <Contribution module={section.module} load={section.section} props={{}} />
      </CardContent>
    </Card>
  ));
}

/**
 * The hints of what is on screen: those about the kind the screen shows,
 * and those about the module whose screens these are, as the address's
 * first part names it.
 */
export function useAssistantHints(): AssistantHintView[] {
  const modules = useActiveModules();
  const allowed = usePermission();
  const shown = useOnScreen();
  const first = useRouterState({ select: (s) => s.location.pathname.split("/")[1] ?? "" });
  return useMemo(() => {
    const screens = new Set<string>();
    if (isModuleId(first)) {
      screens.add(first);
    }
    if (shown) {
      screens.add(shown.kind.slice(0, shown.kind.indexOf(".")));
    }
    return assistantHints(
      modules,
      { kinds: shown ? [shown.kind] : [], modules: [...screens] },
      allowed,
    );
  }, [modules, allowed, shown, first]);
}
