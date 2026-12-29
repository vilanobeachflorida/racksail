import {
  type QueryClient,
  QueryClientProvider,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import type { RouterHistory } from "@tanstack/react-router";
import {
  type ComponentProps,
  lazy,
  type ReactNode,
  type RefObject,
  Suspense,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { type IntlConfig, useIntl } from "react-intl";
import { endKeptTerminals } from "@/design/components/terminal/kept";
import { toast } from "@/design/components/ui/toaster";
import { TooltipProvider } from "@/design/components/ui/tooltip";
import type { ThemeFileURL } from "@/design/theme/files";
import type { ThemeLayers } from "@/design/theme/layers";
import type { Preferences } from "@/design/theme/prefs";
import { ThemeProvider, useTheme } from "@/design/theme/provider";
import { type ApiClient, ApiError, unwrap } from "@/lib/api/client";
import { ApiProvider } from "@/lib/api/context";
import { getSession, savePreferences } from "@/lib/api/operations";
import {
  normalizeTheme,
  type PanelSession,
  permits,
  type SessionPreferences,
  sessionModuleStates,
  themeFileURL,
} from "@/lib/api/session";
import { errorMessage } from "@/lib/errors";
import {
  applyLocale,
  defaultLocale,
  I18nProvider,
  LocaleChoiceProvider,
  loadMessages,
  localeKey,
  preferredLocale,
  shellMessages,
  storedLocale,
} from "@/lib/i18n";
import { type LiveClient, LiveProvider } from "@/lib/live";
import type { Messages } from "@/lib/messages";
import { createQueryClient } from "@/lib/query";
import { loadModules, type ModuleId } from "@/modules/registry";
import type { ModuleEntry } from "@/modules/types";
import { BootError } from "./errors";
import {
  type GeneralPreferences,
  GeneralPreferencesProvider,
  generalForAccount,
  loadGeneral,
  useGeneralPreferences,
} from "./general";
import { takeContinue, visitStorage } from "./identity/continue";
import { SessionProvider, useSignOutWatch } from "./identity/session";
import { StepUpProvider } from "./identity/step-up";
import { messages } from "./messages";
import { type ModuleState, ModulesProvider } from "./modules";
import { createAppRouter, ShellRouter } from "./router";
import { ShellSkeleton } from "./shell";
import { ShellStateProvider } from "./shell-state";

// Signing in, and what someone must do before the panel opens, load only
// when they're needed.
const AuthScreens = lazy(() => import("./identity/sign-in"));
const PendingScreens = lazy(() => import("./identity/pending"));

/** What the session query holds when nobody is signed in. */
const signedOut = { signedOut: true } as const;

export interface AppProps {
  api: ApiClient;
  queryClient?: QueryClient;
  /** The locale to show; by default the one chosen in this browser, or the best match for its languages. */
  locale?: string;
  /** Where the router keeps its location; by default the browser's address bar. */
  history?: RouterHistory;
  /** Called for message formatting problems, such as a missing message. */
  onIntlError?: IntlConfig["onError"];
  /**
   * Who is signed in, what they may do, which modules are on and how the
   * panel looks for them. Read from the panel when left out; null runs
   * without a session, as with a panel that doesn't serve one, where every
   * module counts as on and nothing is hidden for lack of a permission.
   */
  session?: PanelSession | null;
  /** Live data connections; tests give one with fake event sources. */
  live?: LiveClient;
}

/** The web UI: providers, then the shell once the session, modules and messages have loaded. */
export function App({ api, queryClient, locale, history, onIntlError, session, live }: AppProps) {
  const [client] = useState(() => queryClient ?? createQueryClient());
  const [choice, setChoice] = useState<string | null>(() => (locale ? null : storedLocale()));
  const localeChoice = useMemo(
    () => ({
      choice,
      setChoice: (next: string | null) => {
        try {
          if (next === null) {
            window.localStorage.removeItem(localeKey);
          } else {
            window.localStorage.setItem(localeKey, next);
          }
        } catch {
          // The choice lasts until the page is closed.
        }
        setChoice(next);
      },
    }),
    [choice],
  );
  return (
    <ApiProvider client={api}>
      <QueryClientProvider client={client}>
        <LiveProvider {...(live ? { client: live } : {})}>
          <SessionPanel
            api={api}
            given={session}
            chosen={locale ?? choice}
            history={history}
            onIntlError={onIntlError}
            localeChoice={localeChoice}
          />
        </LiveProvider>
      </QueryClientProvider>
    </ApiProvider>
  );
}

/**
 * Reads the session before the shell, unless it was given. A panel that
 * doesn't serve sessions answers 404, and the UI runs without one. Nobody
 * signed in gets the sign-in screens instead of the shell, and someone who
 * must first set up a second step or choose a password gets those. The
 * panel shows the language chosen in this browser, or else the one of the
 * person's profile.
 */
function SessionPanel({
  api,
  given,
  chosen,
  history,
  onIntlError,
  localeChoice,
}: {
  api: ApiClient;
  given: PanelSession | null | undefined;
  /** The language this browser shows, whatever the profile says; null when it has none. */
  chosen: string | null;
  history: RouterHistory | undefined;
  onIntlError: IntlConfig["onError"] | undefined;
  localeChoice: ComponentProps<typeof LocaleChoiceProvider>["value"];
}) {
  const queryClient = useQueryClient();
  const loaded = useQuery({
    queryKey: ["session"],
    queryFn: async () => {
      try {
        return await getSession(api);
      } catch (error) {
        if (error instanceof ApiError && error.status === 404) {
          return null;
        }
        if (error instanceof ApiError && error.status === 401) {
          return signedOut;
        }
        throw error;
      }
    },
    enabled: given === undefined,
    staleTime: Number.POSITIVE_INFINITY,
    retry: false,
  });
  const ready = given !== undefined || loaded.isSuccess;
  const current = given !== undefined ? given : (loaded.data ?? null);
  const out = current !== null && "signedOut" in current;
  const session = current === null || "signedOut" in current ? null : current;
  const locale = chosen ?? preferredLocale(session?.user.locale);
  const refresh = useCallback(async () => {
    if (given === undefined) {
      await queryClient.refetchQueries({ queryKey: ["session"], exact: true });
    }
  }, [queryClient, given]);
  const onSignedOut = useCallback(() => void refresh(), [refresh]);
  // Someone sent here to sign in on their way to a web interface the panel
  // guards goes on to it once signed in.
  useEffect(() => {
    if (session && !session.pending) {
      const next = takeContinue(visitStorage(), window.location.origin);
      if (next) {
        window.location.replace(next);
      }
    }
  }, [session]);
  useSignOutWatch(queryClient, onSignedOut);
  // Terminals that go on while no screen shows them are their person's
  // alone: they end once someone else is signed in, or nobody.
  const person = session?.user.id;
  // biome-ignore lint/correctness/useExhaustiveDependencies: another person is what ends them
  useEffect(() => endKeptTerminals, [person]);
  // Before anyone signs in, the panel wears the theme of the address it
  // was opened at, a reseller's under its own host name; the sign-in
  // screens read the same answer.
  const signIn = useQuery({
    queryKey: ["sign-in-options"],
    queryFn: () => unwrap(api.GET("/api/v1/auth/options")),
    retry: false,
    staleTime: Number.POSITIVE_INFINITY,
    enabled: out,
  });
  const theme = session ? session.theme : out ? normalizeTheme(signIn.data?.theme) : undefined;
  const sessionValue = useMemo(() => ({ session, refresh }), [session, refresh]);
  const states = useMemo(() => (session ? sessionModuleStates(session) : null), [session]);
  const can = useMemo(
    () => (session ? (permission: string) => permits(session.permissions, permission) : undefined),
    [session],
  );
  const waiting = (
    <I18nProvider locale={defaultLocale} messages={shellMessages} onError={onIntlError}>
      <ShellSkeleton />
    </I18nProvider>
  );
  let content: ReactNode;
  if (out) {
    content = (
      <Suspense fallback={waiting}>
        <AuthScreens locale={locale} onSignedIn={() => void refresh()} onIntlError={onIntlError} />
      </Suspense>
    );
  } else if (session?.pending) {
    content = (
      <Suspense fallback={waiting}>
        <PendingScreens
          locale={locale}
          session={session}
          onDone={() => void refresh()}
          onIntlError={onIntlError}
        />
      </Suspense>
    );
  } else {
    content = (
      <Panel
        locale={locale}
        history={history}
        onIntlError={onIntlError}
        moduleStates={states}
        can={can}
      />
    );
  }
  return (
    <SessionTheme api={api} session={session} theme={theme}>
      {ready ? (
        <SessionProvider value={sessionValue}>
          <LocaleChoiceProvider value={localeChoice}>{content}</LocaleChoiceProvider>
        </SessionProvider>
      ) : (
        <I18nProvider locale={defaultLocale} messages={shellMessages} onError={onIntlError}>
          {loaded.isError ? <BootError error={loaded.error} /> : <ShellSkeleton />}
        </I18nProvider>
      )}
    </SessionTheme>
  );
}

/** Tells the person their preferences only apply in this browser for now. */
function PreferencesNotKept({ error }: { error: unknown }) {
  const intl = useIntl();
  return (
    <>{intl.formatMessage(messages.preferencesNotKept, { reason: errorMessage(intl, error) })}</>
  );
}

interface CurrentPreferences {
  display: Preferences | null;
  general: GeneralPreferences | null;
}

/**
 * What a change of preferences changed, as the account keeps them: the
 * values it sets, and those it clears, which then follow the browser or
 * the defaults.
 */
export function changedPreferences(
  before: SessionPreferences,
  after: SessionPreferences,
): { set: SessionPreferences; unset: (keyof SessionPreferences)[] } {
  const set: Record<string, unknown> = {};
  const unset: (keyof SessionPreferences)[] = [];
  const was = before as Record<string, unknown>;
  const is = after as Record<string, unknown>;
  for (const key of new Set([...Object.keys(was), ...Object.keys(is)])) {
    if (is[key] === was[key]) {
      continue;
    }
    if (is[key] === undefined) {
      unset.push(key as keyof SessionPreferences);
    } else {
      set[key] = is[key];
    }
  }
  return { set: set as SessionPreferences, unset };
}

/** Notes the preferences in effect, so a change of one kind is kept along with the other. */
function NotePreferences({ into }: { into: RefObject<CurrentPreferences> }) {
  const { preferences: display } = useTheme();
  const { preferences: general } = useGeneralPreferences();
  useLayoutEffect(() => {
    into.current = { display, general };
  }, [into, display, general]);
  return null;
}

/**
 * Applies the themes and preferences the session brings, or before anyone
 * signs in the theme of the address the panel was opened at, and keeps the
 * person's changes to their preferences with their account.
 */
function SessionTheme({
  api,
  session,
  theme,
  children,
}: {
  api: ApiClient;
  session: PanelSession | null;
  theme: PanelSession["theme"] | undefined;
  children: ReactNode;
}) {
  const server = theme?.server ?? null;
  const reseller = theme?.reseller ?? null;
  const layers = useMemo<ThemeLayers>(() => ({ server, reseller }), [server, reseller]);
  const serverFiles = theme?.files?.server;
  const resellerFiles = theme?.files?.reseller;
  // A layer whose files the session doesn't say where to find has none to
  // show; an empty URL counts as no file.
  const fileURL = useCallback<ThemeFileURL>(
    (layer, path) => {
      const base = layer === "server" ? serverFiles : resellerFiles;
      return base ? themeFileURL(base, path) : "";
    },
    [serverFiles, resellerFiles],
  );
  const signedIn = session !== null;
  // The account keeps both kinds of preferences as one document, which
  // other browsers change too. A change sends what the account keeps now,
  // read again, with only what this change changed: neither what another
  // browser chose since nor a value this browser can't show, such as a time
  // zone it doesn't know, goes back. Saves wait for each other, so each
  // starts from what the one before kept.
  const now = useRef<CurrentPreferences>({ display: null, general: null });
  const saving = useRef<Promise<void>>(Promise.resolve());
  const keep = useCallback(
    (change: Partial<CurrentPreferences>) => {
      if (!signedIn) {
        return;
      }
      const was = now.current;
      const { set, unset } = change.display
        ? changedPreferences(was.display ?? {}, change.display)
        : changedPreferences(
            was.general ? generalForAccount(was.general) : {},
            generalForAccount(change.general ?? loadGeneral()),
          );
      saving.current = saving.current
        .then(async () => {
          const kept: SessionPreferences = { ...(await getSession(api)).preferences, ...set };
          for (const key of unset) {
            delete kept[key];
          }
          await savePreferences(api, kept);
        })
        .catch((error: unknown) => {
          toast.error(<PreferencesNotKept error={error} />);
        });
    },
    [api, signedIn],
  );
  const keepDisplay = useCallback((display: Preferences) => keep({ display }), [keep]);
  const keepGeneral = useCallback((general: GeneralPreferences) => keep({ general }), [keep]);
  const kept = session?.preferences ?? null;
  return (
    <ThemeProvider
      layers={layers}
      fileURL={fileURL}
      {...(theme?.brandName ? { brandName: theme.brandName } : {})}
      {...(theme?.customCSS ? { customCSSURL: theme.customCSS } : {})}
      preferences={kept}
      onPreferencesChange={keepDisplay}
    >
      <GeneralPreferencesProvider account={kept} onPreferencesChange={keepGeneral}>
        <NotePreferences into={now} />
        {children}
      </GeneralPreferencesProvider>
    </ThemeProvider>
  );
}

interface Loaded {
  modules: ModuleEntry[];
  messages: Messages;
}

/**
 * Loads every module's entry file and the messages they need. Entries are
 * small: what the first screen shows, with the rest of each module loading
 * after it, and the screens they declare on first visit.
 */
async function load(locale: string): Promise<Loaded> {
  const modules = await loadModules();
  const messages = await loadMessages(
    locale,
    modules.map((module) => module.id),
  );
  return { modules, messages };
}

function Panel({
  locale,
  history,
  onIntlError,
  moduleStates,
  can,
}: {
  locale: string;
  history: RouterHistory | undefined;
  onIntlError: IntlConfig["onError"] | undefined;
  moduleStates: Partial<Record<ModuleId, ModuleState>> | null;
  can: ((permission: string) => boolean) | undefined;
}) {
  const queryClient = useQueryClient();
  const { preferences: general } = useGeneralPreferences();
  const loaded = useQuery({
    queryKey: ["panel", locale],
    queryFn: () => load(locale),
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: Number.POSITIVE_INFINITY,
    retry: false,
  });
  const modules = loaded.data?.modules;
  const router = useMemo(
    () => (modules ? createAppRouter(modules, queryClient, history) : null),
    [modules, queryClient, history],
  );
  const assistant = modules?.find((m) => m.assistant)?.assistant ?? null;

  useEffect(() => applyLocale(locale), [locale]);

  if (loaded.isError || !loaded.data || !router) {
    return (
      <I18nProvider locale={defaultLocale} messages={shellMessages} onError={onIntlError}>
        {loaded.isError ? <BootError error={loaded.error} /> : <ShellSkeleton />}
      </I18nProvider>
    );
  }
  return (
    <I18nProvider
      locale={locale}
      messages={loaded.data.messages}
      onError={onIntlError}
      {...(general.timeZone ? { timeZone: general.timeZone } : {})}
      {...(general.hourCycle ? { hourCycle: general.hourCycle } : {})}
    >
      <TooltipProvider delayDuration={400}>
        <ModulesProvider
          modules={loaded.data.modules}
          states={moduleStates}
          {...(can ? { can } : {})}
        >
          <ShellStateProvider assistant={assistant}>
            <StepUpProvider>
              <ShellRouter router={router} />
            </StepUpProvider>
          </ShellStateProvider>
        </ModulesProvider>
      </TooltipProvider>
    </I18nProvider>
  );
}
