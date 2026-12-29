import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { IntlProvider, useIntl } from "react-intl";
import { ScreenSkeleton } from "@/app/screens/catalog";
import { defaultLocale, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import { isPseudoLocale } from "@/lib/pseudo-locales";

/*
 * The words of the module's screens are a catalog of their own, which
 * loads the first time one of its screens or its card shows: the shell
 * loads the words of what it shows itself, the module's name, entry, route
 * titles and card title, from messages/en.json before it renders, and its
 * description, commands, hints and kind's words from messages/rest/en.json
 * after; the screens' words are in screens/messages/en.json.
 */

const catalogs = import.meta.glob<Messages>("./screens/messages/*.json", {
  import: "default",
});

/** The screens' messages in a locale: English, with any translation on top. */
export async function loadMigrationMessages(locale: string): Promise<Messages> {
  if (isPseudoLocale(locale)) {
    const [{ pseudoMessages }, english] = await Promise.all([
      import("@/lib/pseudo"),
      loadMigrationMessages(defaultLocale),
    ]);
    return pseudoMessages(english, locale);
  }
  const layers = locale === defaultLocale ? [defaultLocale] : [defaultLocale, locale];
  const loaded = await Promise.all(
    layers.map((layer) => catalogs[`./screens/messages/${layer}.json`]?.() ?? Promise.resolve({})),
  );
  return Object.assign({}, ...loaded);
}

/** Shows its children with the module's screens' words beside the rest, once they have loaded. */
export function MigrationMessages({
  children,
  fallback = <ScreenSkeleton />,
}: {
  children: ReactNode;
  fallback?: ReactNode;
}) {
  const intl = useIntl();
  const locale = useShownLocale();
  const loaded = useQuery({
    queryKey: ["migration-messages", locale],
    queryFn: () => loadMigrationMessages(locale),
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
