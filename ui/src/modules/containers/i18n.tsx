import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { IntlProvider, useIntl } from "react-intl";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";

// The shell loads the module's entry catalog, messages/en.json, before the
// first screen, so it holds only what that screen shows: the module's name,
// its entry in the sidebar, its routes' titles and the home card's title. The words
// of its rest, such as its commands, hints, inbox actions and kinds' names,
// are in messages/rest/, which the shell loads after the first screen. The
// screens' words are in messages/screens/, which load with the first of
// them, and the home card's in messages/card/, which load with it, so the
// panel's first screen stays in its budget.
const catalogs = {
  screens: import.meta.glob<Messages>("./messages/screens/*.json", { import: "default" }),
  card: import.meta.glob<Messages>("./messages/card/*.json", { import: "default" }),
};

/** The module's catalogs that load apart from the shell's. */
export type ContainersCatalog = keyof typeof catalogs;

function load(catalog: ContainersCatalog, locale: string): Promise<Messages> {
  const loader = catalogs[catalog][`./messages/${catalog}/${locale}.json`];
  return loader ? loader() : Promise.resolve({});
}

/** A catalog's messages in a locale: English, with any translation on top. */
export async function loadContainersMessages(
  locale: string,
  catalog: ContainersCatalog = "screens",
): Promise<Messages> {
  if (isPseudoLocale(locale)) {
    const [{ pseudoMessages }, english] = await Promise.all([
      import("@/lib/pseudo"),
      load(catalog, defaultLocale),
    ]);
    return pseudoMessages(english, locale);
  }
  const layers = locale === defaultLocale ? [defaultLocale] : [defaultLocale, locale];
  return Object.assign({}, ...(await Promise.all(layers.map((l) => load(catalog, l)))));
}

/** Shows its children with one of the module's catalogs beside the messages already loaded. */
export function ContainersMessages({
  children,
  catalog = "screens",
  fallback = <ScreenSkeleton />,
}: {
  children: ReactNode;
  catalog?: ContainersCatalog;
  fallback?: ReactNode;
}) {
  const intl = useIntl();
  const locale = useShownLocale();
  const loaded = useQuery({
    queryKey: ["containers-messages", catalog, locale],
    queryFn: () => loadContainersMessages(locale, catalog),
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: Number.POSITIVE_INFINITY,
    retry: false,
  });
  const messages = useMemo(
    () => (loaded.data ? { ...(intl.messages as Record<string, string>), ...loaded.data } : null),
    [intl.messages, loaded.data],
  );
  if (loaded.isError) {
    // The route's error screen says what went wrong.
    throw loaded.error;
  }
  if (!messages) {
    return fallback;
  }
  return (
    <IntlProvider
      locale={intl.locale}
      defaultLocale={intl.defaultLocale}
      messages={messages}
      onError={intl.onError}
      {...(intl.timeZone ? { timeZone: intl.timeZone } : {})}
      formats={intl.formats}
      defaultFormats={intl.defaultFormats}
      textComponent={intl.textComponent}
    >
      {children}
    </IntlProvider>
  );
}

/** A screen of the module, with the panel's screen messages and its own. */
export function ContainersScreen({ children }: { children: ReactNode }) {
  return (
    <ScreenMessages>
      <ContainersMessages>{children}</ContainersMessages>
    </ScreenMessages>
  );
}
