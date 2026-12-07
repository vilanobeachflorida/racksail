import { Link, Outlet, useParams } from "@tanstack/react-router";
import { BookOpen, Power, PowerOff } from "lucide-react";
import { lazy, Suspense, useEffect, useState } from "react";
import { useIntl } from "react-intl";
import { NotFound } from "@/app/errors";
import { isOn, useModuleStates, useModules, usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { docsURL } from "@/app/topbar";
import { Button } from "@/design/components/ui/button";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { whenIdle } from "@/lib/idle";
import { isModuleId } from "@/modules/registry";
import { ScreenSkeleton } from "../catalog";
import { type ChangeRequest, useChangeFlow } from "../changes/flow";
import { resourceMessages as m, panelMessages } from "../messages";
import {
  type Kind,
  kindAt,
  kindNoun,
  kindNouns,
  kindPlural,
  kindTitle,
  moduleName,
  resourceTitle,
  useKinds,
} from "./kinds";
import { isMissing, useResource } from "./queries";

interface RouteParams {
  module?: string;
  plural?: string;
  id?: string;
}

// The change dialog that turns a module on loads when the browser is first
// idle after ModuleOff shows, or as the dialog opens, so the screens that
// show ModuleOff in place of their own don't load it with them.
const loadDialog = () => import("../changes/dialog");
const ChangeDialog = lazy(() => loadDialog().then((dialog) => ({ default: dialog.ChangeDialog })));

/** The kind and resource a generic screen's path names. */
export function useRouteKind() {
  const params = useParams({ strict: false }) as RouteParams;
  const kinds = useKinds();
  const kind =
    kinds.data && params.module && params.plural
      ? kindAt(kinds.data, params.module, params.plural)
      : undefined;
  return {
    module: params.module ?? "",
    id: params.id,
    kinds: kinds.data ?? [],
    kind,
    pending: kinds.isPending,
    error: kinds.error,
    refetch: kinds.refetch,
  };
}

/** Whether a module is one this panel knows: a bundled module, or the core. */
function knownModule(id: string, kinds: readonly Kind[]): boolean {
  return isModuleId(id) || kinds.some((k) => k.module === id);
}

/**
 * What shows for a module that is off, in place of its screens: what it
 * would do, turning it on for people who may, through its preview, and
 * where to read about it.
 */
export function ModuleOff({ module }: { module: string }) {
  const intl = useIntl();
  const api = useApi();
  const modules = useModules();
  const allowed = usePermission();
  const flow = useChangeFlow();
  const [open, setOpen] = useState(false);
  // Once open, the dialog stays mounted, so it closes as it would have.
  const [opened, setOpened] = useState(false);
  const mayTurnOn = allowed("core.module.turn_on");
  // A load that fails here is tried again as the dialog opens.
  useEffect(
    () => (mayTurnOn ? whenIdle(() => void loadDialog().catch(() => {})) : undefined),
    [mayTurnOn],
  );
  const ui = modules.find((m) => m.id === module);
  const name = moduleName(intl, modules, module, panelMessages.resourcesPanel);
  const turnOnTitle = intl.formatMessage(m.moduleOffTurnOn, { module: name });
  // Turning a module on turns on the modules it needs with it.
  const turnOn: ChangeRequest = {
    send: async ({ dryRun, idempotencyKey }) =>
      (await unwrap(
        api.POST("/api/v1/modules/{id}/actions/turn_on", {
          params: {
            path: { id: module },
            ...(dryRun ? { query: { dryRun } } : {}),
            ...(idempotencyKey ? { header: { "Idempotency-Key": idempotencyKey } } : {}),
          },
        }),
      )) as unknown as ChangeSet,
  };
  return (
    <div className="mx-auto max-w-3xl">
      <EmptyState
        icon={PowerOff}
        headingLevel={1}
        title={intl.formatMessage(m.moduleOff, { module: name })}
        description={ui?.description ? intl.formatMessage(ui.description) : undefined}
        action={
          <>
            {mayTurnOn ? (
              <Button
                onClick={() => {
                  setOpened(true);
                  setOpen(true);
                  // What kept it from planning shows in the dialog.
                  flow.preview(turnOn).catch(() => {});
                }}
              >
                <Power aria-hidden="true" />
                {turnOnTitle}
              </Button>
            ) : null}
            <Button asChild variant="outline">
              <a href={`${docsURL}modules/${module}/`} target="_blank" rel="noreferrer">
                <BookOpen aria-hidden="true" />
                {intl.formatMessage(m.moduleOffDocs)}
              </a>
            </Button>
          </>
        }
      />
      {opened ? (
        <Suspense fallback={null}>
          <ChangeDialog open={open} onOpenChange={setOpen} title={turnOnTitle} flow={flow} />
        </Suspense>
      ) : null}
    </div>
  );
}

/**
 * /<module>: names the module in the breadcrumb, and leads to its kinds'
 * screens. Paths no module or kind has show that the page doesn't exist.
 */
export default function ModuleLayout() {
  const intl = useIntl();
  const modules = useModules();
  const { module, kinds, pending, error, refetch } = useRouteKind();
  const known = !pending && knownModule(module, kinds);
  usePageTitle(known ? moduleName(intl, modules, module, panelMessages.resourcesPanel) : undefined);
  if (pending) {
    return <ScreenSkeleton />;
  }
  if (error && kinds.length === 0) {
    return (
      <ErrorState
        title={intl.formatMessage(m.kindsFailed)}
        error={error}
        headingLevel={1}
        onRetry={() => void refetch()}
      />
    );
  }
  if (!known) {
    return <NotFound />;
  }
  return <Outlet />;
}

/** /<module>/<plural>: names the kind in the breadcrumb, while its module is on. */
export function KindLayout() {
  const intl = useIntl();
  const states = useModuleStates();
  const { kind, pending, module } = useRouteKind();
  usePageTitle(kind ? kindPlural(intl, kind) : undefined);
  if (pending) {
    return <ScreenSkeleton />;
  }
  if (!kind) {
    return <NotFound />;
  }
  if (isModuleId(module) && !isOn(states, module)) {
    return <ModuleOff module={module} />;
  }
  return <Outlet />;
}

/** What shows for a resource that isn't there, or no longer is. */
function ResourceGone({ kind }: { kind: Kind }) {
  const intl = useIntl();
  return (
    <div className="mx-auto flex max-w-xl flex-col items-start gap-4 py-12">
      <h1 className="font-semibold text-2xl">
        {intl.formatMessage(m.goneTitle, { kind: kindNoun(intl, kind) })}
      </h1>
      <p className="text-muted-foreground">{intl.formatMessage(m.goneBody)}</p>
      <Button asChild>
        <Link activeOptions={{ exact: true }} to={`/${kind.module}/${kind.plural}`}>
          {intl.formatMessage(m.goneBack, { kinds: kindNouns(intl, kind) })}
        </Link>
      </Button>
    </div>
  );
}

/** /<module>/<plural>/<id>: names the resource in the breadcrumb and the browser tab. */
export function ResourceLayout() {
  const intl = useIntl();
  const { kind, id } = useRouteKind();
  const resource = useResource(kind, id);
  const title = kind && resource.data ? resourceTitle(kind, resource.data, intl) : undefined;
  usePageTitle(title, title && kind ? `${title} · ${kindTitle(intl, kind)}` : undefined);
  if (!kind) {
    return null;
  }
  if (resource.isPending) {
    return <ScreenSkeleton />;
  }
  if (resource.isError) {
    return isMissing(resource.error) ? (
      <ResourceGone kind={kind} />
    ) : (
      <ErrorState
        title={intl.formatMessage(m.resourceFailed, { kind: kindNoun(intl, kind) })}
        error={resource.error}
        headingLevel={1}
        onRetry={() => void resource.refetch()}
      />
    );
  }
  return <Outlet />;
}
