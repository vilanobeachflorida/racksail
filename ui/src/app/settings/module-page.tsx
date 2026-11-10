import { lazyRouteComponent, useParams } from "@tanstack/react-router";
import type { LazyComponent, SettingsPage, ShellModule } from "@/modules/types";
import { SettingsSections } from "../contributions";
import { NotFound } from "../errors";
import { useModules } from "../modules";
import { findSettingsPage } from "../router";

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
 * the sections other modules add to it.
 */
export default function ModuleSettingsPage() {
  const params = useParams({ strict: false }) as { module?: string; page?: string };
  const module = useModules().find((m) => m.id === params.module);
  const page = findSettingsPage(module, params.page);
  if (!module || !page) {
    return <NotFound />;
  }
  const Page = settingsPage(page);
  return (
    <>
      <Page />
      <div className="mx-auto mt-6 flex max-w-3xl flex-col gap-6 empty:hidden">
        <SettingsSections page={`${module.id}/${page.id}`} />
      </div>
    </>
  );
}
