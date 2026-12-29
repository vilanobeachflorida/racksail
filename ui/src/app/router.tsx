import type { QueryClient } from "@tanstack/react-query";
import {
  type AnyRoute,
  createRootRouteWithContext,
  createRoute,
  createRouter,
  lazyRouteComponent,
  Outlet,
  type RouterHistory,
  RouterProvider,
} from "@tanstack/react-router";
import { lazy, Suspense } from "react";
import type { MessageDescriptor } from "react-intl";
import { isModuleId } from "@/modules/registry";
import type { ModuleEntry, SettingsPage, ShellModule } from "@/modules/types";
import { NotFound, RouteError } from "./errors";
import { Home } from "./home";
import { messages } from "./messages";
import { isOn, type ModuleLoading, useModuleLoading, useModuleStates } from "./modules";
import { ScreenMessages, ScreenOutlet, ScreenSkeleton, screen } from "./screens/catalog";
import { Shell } from "./shell";

declare module "@tanstack/react-router" {
  interface StaticDataRouteOption {
    /** The page title, shown in the browser tab and the breadcrumb. */
    title?: MessageDescriptor;
    /**
     * The title of a page a module's rest declares, such as one of its
     * settings pages, from the route's params; the rest has loaded by the
     * time the page shows.
     */
    moduleTitle?: (
      modules: readonly ShellModule[],
      params: Readonly<Record<string, string>>,
    ) => MessageDescriptor | undefined;
  }
}

export interface RouterContext {
  queryClient: QueryClient;
  /** What screens wait for before they show; nothing without it. */
  modules?: ModuleLoading;
}

/** A module's settings page, which its rest declares. */
export function findSettingsPage(
  module: ShellModule | undefined,
  id: string | undefined,
): SettingsPage | undefined {
  return module?.settings?.find((page) => page.id === id);
}

// A module's settings page, with the sections other modules add to it.
const moduleSettingsPage = () => import("./settings/module-page");

// It loads only once a screen of a module that is off opens.
const ModuleOff = lazy(() =>
  import("./screens/resources/layout").then((l) => ({ default: l.ModuleOff })),
);

/**
 * A module's own screens, or, while it's off, the screen that says so and
 * offers to turn it on: they mount whatever the module's state, and would
 * otherwise offer what only fails at the preview.
 */
function ModuleGate({ module }: { module: string }) {
  const states = useModuleStates();
  if (isModuleId(module) && !isOn(states, module)) {
    return (
      <ScreenMessages>
        <Suspense fallback={<ScreenSkeleton />}>
          <ModuleOff module={module} />
        </Suspense>
      </ScreenMessages>
    );
  }
  return <Outlet />;
}

/** Waits for the rests of the modules that are on, and of the route's own module when it has one. */
function waitForRests(module?: (params: Readonly<Record<string, string>>) => string) {
  return async ({
    context,
    params,
  }: {
    context: RouterContext;
    params: Readonly<Record<string, string>>;
  }) => {
    await context.modules?.ready(module?.(params));
  };
}

/**
 * What keeps a module's screen of one thing, such as /disks/$diskId, off
 * /disks/new, the generic form for a new one: the router ranks a module's
 * static path above a generic one whatever comes after it, so the screen
 * would take "new" for an ID. A module with a form of its own names that
 * path itself.
 */
function exceptNew(path: string) {
  const param = /^\/[^/$]+\/\$(\w+)(?:\/|$)/.exec(path)?.[1];
  if (!param) {
    return {};
  }
  return {
    params: {
      parse: (raw: Record<string, string>) => (raw[param] === "new" ? false : raw),
    },
  };
}

/**
 * The router, told what its screens wait for: every screen but the home
 * screen shows once the rests of the modules that are on have loaded, so
 * whatever they add to it is there when it does.
 */
export function ShellRouter({ router }: { router: ReturnType<typeof createAppRouter> }) {
  const modules = useModuleLoading();
  return <RouterProvider router={router} context={{ modules }} />;
}

/**
 * Builds the router from the shell's own routes and the routes of the given
 * modules. Each module's screens live under /<module id>, and its settings
 * pages under /settings/<module id>/<page id>. Screens load on first visit.
 *
 * Every kind of resource has generic screens at /<module>/<plural> until its
 * module has screens of its own: a module's routes are static, so they take
 * the paths they name, and the generic ones answer the rest.
 */
export function createAppRouter(
  modules: readonly Pick<ModuleEntry, "id" | "name" | "routes">[],
  queryClient: QueryClient,
  history?: RouterHistory,
) {
  const root = createRootRouteWithContext<RouterContext>()({
    component: Shell,
    notFoundComponent: NotFound,
  });
  const waits = waitForRests();
  const settings = createRoute({
    getParentRoute: () => root,
    path: "settings",
    loader: waits,
    staticData: { title: messages.settingsTitle },
  });
  const appearance = createRoute({
    getParentRoute: () => settings,
    path: "appearance",
    staticData: { title: messages.appearanceTitle },
  });
  // Your own account, under Settings.
  const accountPage = (
    path: string,
    title: MessageDescriptor,
    page: Parameters<typeof lazyRouteComponent>[0],
  ) =>
    createRoute({
      getParentRoute: () => settings,
      path,
      component: lazyRouteComponent(page),
      staticData: { title },
    });
  const settingsTree = settings.addChildren([
    createRoute({
      getParentRoute: () => settings,
      path: "/",
      component: screen(() => import("./settings/index")),
    }),
    createRoute({
      getParentRoute: () => settings,
      path: "general",
      component: screen(() => import("./settings/general")),
      staticData: { title: messages.generalTitle },
    }),
    accountPage("profile", messages.routeProfile, () => import("./identity/account/profile")),
    accountPage("security", messages.routeSecurity, () => import("./identity/account/security")),
    accountPage("sessions", messages.routeSessions, () => import("./identity/account/sessions")),
    accountPage("tokens", messages.routeTokens, () => import("./identity/account/tokens")),
    accountPage("ssh-keys", messages.routeSSHKeys, () => import("./identity/account/ssh-keys")),
    accountPage(
      "sign-in",
      messages.routeSignIn,
      () => import("./identity/people/sign-in-settings"),
    ),
    appearance.addChildren([
      createRoute({
        getParentRoute: () => appearance,
        path: "/",
        component: screen(() => import("./settings/appearance")),
      }),
      createRoute({
        getParentRoute: () => appearance,
        path: "theme",
        component: screen(() => import("./settings/theme-editor")),
        staticData: { title: messages.themeEditorTitle },
      }),
    ]),
    createRoute({
      getParentRoute: () => settings,
      path: "modules",
      component: screen(() => import("./settings/modules")),
      staticData: { title: messages.modulesTitle },
    }),
    createRoute({
      getParentRoute: () => settings,
      path: "rules",
      component: screen(() => import("./settings/rules")),
      staticData: { title: messages.rulesTitle },
    }),
    createRoute({
      getParentRoute: () => settings,
      path: "notifications",
      component: screen(() => import("./settings/notifications")),
      staticData: { title: messages.notifyTitle },
    }),
    createRoute({
      getParentRoute: () => settings,
      path: "updates",
      component: screen(() => import("./settings/updates")),
      staticData: { title: messages.updatesTitle },
    }),
    createRoute({
      getParentRoute: () => settings,
      path: "certificates",
      component: screen(() => import("./settings/certificates")),
      staticData: { title: messages.certificatesTitle },
    }),
    createRoute({
      getParentRoute: () => settings,
      path: "usb-stick",
      component: screen(() => import("./stick/settings")),
      staticData: { title: messages.usbStickTitle },
    }),
    createRoute({
      getParentRoute: () => settings,
      path: "power",
      component: screen(() => import("./power/page")),
      staticData: { title: messages.powerTitle },
    }),
    // Modules' settings pages, which their rests declare.
    createRoute({
      getParentRoute: () => settings,
      path: "$module/$page",
      component: lazyRouteComponent(moduleSettingsPage),
      // The page waits for the module's rest, which declares it, and for
      // its code, so it shows at once.
      loader: async ({ context, params }) => {
        const [module, { preloadSettingsPage }] = await Promise.all([
          context.modules?.ready(params.module),
          moduleSettingsPage(),
        ]);
        await preloadSettingsPage(module, params.page);
      },
      staticData: {
        moduleTitle: (shown, params) =>
          findSettingsPage(
            shown.find((m) => m.id === params.module),
            params.page,
          )?.title,
      },
    }),
  ]);

  // The panel's own screens: jobs, events, changes, search and resources.
  const jobs = createRoute({
    getParentRoute: () => root,
    path: "jobs",
    loader: waits,
    component: ScreenOutlet,
    staticData: { title: messages.jobsTitle },
  });
  const changes = createRoute({
    getParentRoute: () => root,
    path: "changes",
    loader: waits,
    component: ScreenOutlet,
    staticData: { title: messages.changesTitle },
  });
  const panelScreens = [
    jobs.addChildren([
      createRoute({
        getParentRoute: () => jobs,
        path: "/",
        component: lazyRouteComponent(() => import("./screens/jobs/list")),
      }),
      createRoute({
        getParentRoute: () => jobs,
        path: "$jobId",
        component: lazyRouteComponent(() => import("./screens/jobs/detail")),
      }),
    ]),
    changes.addChildren([
      createRoute({
        getParentRoute: () => changes,
        path: "/",
        component: lazyRouteComponent(() => import("./screens/changes/list")),
      }),
      createRoute({
        getParentRoute: () => changes,
        path: "$changeSetId",
        component: lazyRouteComponent(() => import("./screens/changes/detail")),
      }),
    ]),
    createRoute({
      getParentRoute: () => root,
      path: "events",
      loader: waits,
      component: screen(() => import("./screens/events/screen")),
      staticData: { title: messages.eventsTitle },
    }),
    createRoute({
      getParentRoute: () => root,
      path: "search",
      loader: waits,
      component: screen(() => import("./screens/search/page")),
      staticData: { title: messages.searchTitle },
    }),
    createRoute({
      getParentRoute: () => root,
      path: "resources",
      loader: waits,
      component: screen(() => import("./screens/resources/index")),
      staticData: { title: messages.resourcesTitle },
    }),
    // The setup wizard, which the first visit after installing opens.
    createRoute({
      getParentRoute: () => root,
      path: "welcome",
      loader: waits,
      component: screen(() => import("./onboarding/wizard")),
      staticData: { title: messages.welcomeTitle },
    }),
    // The pages add-ons serve, which their entries open.
    createRoute({
      getParentRoute: () => root,
      path: "addons/$addon/$",
      loader: waits,
      component: lazyRouteComponent(() => import("./screens/addon")),
    }),
  ];

  // The generic screens of every kind: /<module>/<plural>[/new | /<id>[/edit]].
  const moduleRoute = createRoute({
    getParentRoute: () => root,
    path: "$module",
    loader: waitForRests((params) => params.module ?? ""),
    component: screen(() => import("./screens/resources/layout")),
  });
  const kindRoute = createRoute({
    getParentRoute: () => moduleRoute,
    path: "$plural",
    component: lazyRouteComponent(() => import("./screens/resources/layout"), "KindLayout"),
  });
  const resourceRoute = createRoute({
    getParentRoute: () => kindRoute,
    path: "$id",
    component: lazyRouteComponent(() => import("./screens/resources/layout"), "ResourceLayout"),
  });
  const generic = moduleRoute.addChildren([
    createRoute({
      getParentRoute: () => moduleRoute,
      path: "/",
      component: lazyRouteComponent(() => import("./screens/resources/module")),
    }),
    kindRoute.addChildren([
      createRoute({
        getParentRoute: () => kindRoute,
        path: "/",
        component: lazyRouteComponent(() => import("./screens/resources/list")),
      }),
      createRoute({
        getParentRoute: () => kindRoute,
        path: "new",
        component: lazyRouteComponent(() => import("./screens/resources/form")),
        staticData: { title: messages.resourcesNew },
      }),
      resourceRoute.addChildren([
        createRoute({
          getParentRoute: () => resourceRoute,
          path: "/",
          component: lazyRouteComponent(() => import("./screens/resources/detail")),
        }),
        createRoute({
          getParentRoute: () => resourceRoute,
          path: "edit",
          component: lazyRouteComponent(() => import("./screens/resources/form"), "EditResource"),
          staticData: { title: messages.resourcesEdit },
        }),
      ]),
    ]),
  ]);

  // People and access: users, roles, accounts and the audit log.
  const section = (
    path: string,
    title: MessageDescriptor,
    list: Parameters<typeof lazyRouteComponent>[0],
    item?: {
      param: string;
      title: MessageDescriptor;
      page: Parameters<typeof lazyRouteComponent>[0];
    },
  ) => {
    const base = createRoute({
      getParentRoute: () => root,
      path,
      loader: waits,
      staticData: { title },
    });
    const children: AnyRoute[] = [
      createRoute({ getParentRoute: () => base, path: "/", component: lazyRouteComponent(list) }),
    ];
    if (item) {
      children.push(
        createRoute({
          getParentRoute: () => base,
          path: `$${item.param}`,
          component: lazyRouteComponent(item.page),
          staticData: { title: item.title },
        }),
      );
    }
    return base.addChildren(children);
  };
  const routes: AnyRoute[] = [
    createRoute({
      getParentRoute: () => root,
      path: "/",
      component: Home,
      staticData: { title: messages.homeTitle },
    }),
    settingsTree,
    ...panelScreens,
    generic,
    section("users", messages.navUsers, () => import("./identity/people/users"), {
      param: "userId",
      title: messages.routeUser,
      page: () => import("./identity/people/user"),
    }),
    section("accounts", messages.navAccounts, () => import("./identity/people/accounts"), {
      param: "accountId",
      title: messages.routeAccount,
      page: () => import("./identity/people/account"),
    }),
    section("roles", messages.routeRoles, () => import("./identity/people/roles")),
    section("audit", messages.navAudit, () => import("./identity/people/audit")),
  ];
  for (const module of modules) {
    if (module.routes?.length) {
      const gate = () => <ModuleGate module={module.id} />;
      const base = createRoute({
        getParentRoute: () => root,
        path: module.id,
        component: gate,
        loader: waitForRests(() => module.id),
        staticData: { title: module.name },
      });
      const children: AnyRoute[] = module.routes.map((route) =>
        createRoute({
          getParentRoute: () => base,
          path: route.path,
          component: lazyRouteComponent(route.screen),
          staticData: { title: route.title },
          ...exceptNew(route.path),
        }),
      );
      // Without a first screen of its own, the module's page lists its kinds.
      if (!module.routes.some((route) => route.path === "/" || route.path === "")) {
        children.push(
          createRoute({
            getParentRoute: () => base,
            path: "/",
            component: screen(() => import("./screens/resources/module")),
          }),
        );
      }
      routes.push(base.addChildren(children));
    }
  }
  return createRouter({
    routeTree: root.addChildren(routes),
    context: { queryClient },
    // Every route catches what its screen throws, so a screen that fails
    // leaves the rest of the shell working.
    defaultErrorComponent: RouteError,
    defaultPreload: "intent",
    // Scroll positions are restored along the browser's own history. What
    // restores them listens on the page for good, so an app on a memory
    // history, as tests render many of on one page, goes without it.
    scrollRestoration: history === undefined,
    ...(history ? { history } : {}),
  });
}
