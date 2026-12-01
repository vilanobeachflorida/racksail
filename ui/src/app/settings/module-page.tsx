import { lazyRouteComponent, useParams } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import type { LazyComponent, SettingsPage, ShellModule } from "@/modules/types";
import { SettingsSections } from "../contributions";
import { NotFound } from "../errors";
import { useModules } from "../modules";
import { findSettingsPage } from "../router";
import { SettingsFrame } from "./frame";

// One component per settings page, so its code loads once and the page
// shows at once whenever it is opened again.
const pages = new WeakMap<LazyComponent, ReturnType<typeof lazyRouteComponent>>();

function settingsPage(page: SettingsPage) {
  let found = pages.get(page.page);
  if (!found) {
    found = lazyRouteComponent(page.page);
    pages.set(page.page, found);
  }
  return found;
}

/** Loads the code of a module's settings page before the page shows. */
export async function preloadSettingsPage(module: ShellModule | undefined, id: string) {
  const page = findSettingsPage(module, id);
  if (page) {
    await settingsPage(page).preload?.();
  }
}

/**
 * /settings/<module id>/<page id>: a module's settings page, followed by
 * the sections other modules add to it. The page's title and description
 * come from its declaration, as Settings lists it, so every module's page
 * has the same heading where the panel's own have theirs, and the page
 * itself holds only its settings.
 */
export default function ModuleSettingsPage() {
  const intl = useIntl();
  const params = useParams({ strict: false }) as { module?: string; page?: string };
  const module = useModules().find((m) => m.id === params.module);
  const page = findSettingsPage(module, params.page);
  if (!module || !page) {
    return <NotFound />;
  }
  const Page = settingsPage(page);
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(page.title)}</h1>
        {page.description ? (
          <p className="max-w-prose text-muted-foreground">
            {intl.formatMessage(page.description)}
          </p>
        ) : null}
      </header>
      <SettingsFrame.Provider value={true}>
        <Page />
      </SettingsFrame.Provider>
      <div className="flex flex-col gap-6 empty:hidden">
        <SettingsSections page={`${module.id}/${page.id}`} />
      </div>
    </div>
  );
}
