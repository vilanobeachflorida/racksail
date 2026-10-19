import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { IntlProvider, useIntl } from "react-intl";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";

// The module's entry catalog, messages/en.json, loads with the shell, so it
// holds only what the shell shows before a screen of the module opens:
// names, routes, commands, the home card, hints, the inbox, the kinds'
// names and errors. The screens' words are in messages/screens/, which
// load with the first of them, so the panel's first screen stays in its
// budget.
const catalogs = import.meta.glob<Messages>("./messages/screens/*.json", { import: "default" });

function load(locale: string): Promise<Messages> {
  const loader = catalogs[`./messages/screens/${locale}.json`];
  return loader ? loader() : Promise.resolve({});
}

/** The screens' messages in a locale: English, with any translation on top. */
export async function loadContainersMessages(locale: string): Promise<Messages> {
  if (isPseudoLocale(locale)) {
    const [{ pseudoMessages }, english] = await Promise.all([
      import("@/lib/pseudo"),
      load(defaultLocale),
    ]);
    return pseudoMessages(english, locale);
  }
  const layers = locale === defaultLocale ? [defaultLocale] : [defaultLocale, locale];
  return Object.assign({}, ...(await Promise.all(layers.map(load))));
}

/** Shows its children with the module's screen messages beside those already loaded. */
export function ContainersMessages({
  children,
  fallback = <ScreenSkeleton />,
}: {
  children: ReactNode;
  fallback?: ReactNode;
}) {
  const intl = useIntl();
  const locale = useShownLocale();
  const loaded = useQuery({
    queryKey: ["containers-messages", locale],
    queryFn: () => loadContainersMessages(locale),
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
